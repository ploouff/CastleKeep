package wallet

// A wallet opened from its file may be behind: the file can be an older copy
// (a downloaded backup, or the server's copy from just before the last
// trade). Its newest state may then have been replaced since, and its secret
// given to the exchange. Publishing that state would cost the user the whole
// vault (Bitcoin and Litecoin), and nothing new could be agreed. So:
//
//   - After opening a file, the wallet asks the exchange for each vault's newest
//     state (/v1/vault/look) before it signs or publishes anything there, and
//     takes over what it's missing. It believes only what it can check: every
//     state must carry the user's own signature, and every new vault output the
//     exchange's signatures on what gets the coins out.
//   - Its secret for the newest state isn't in the old file, but it follows from
//     the vault's key (stateSecret), so trading goes on. (Vaults from before that
//     had random secrets: then the wallet can only settle, or leave it to the
//     exchange or the watchtower to publish the newest state.)
//   - If the exchange doesn't answer, a separate watchtower can say whether the
//     state is the newest. If neither can, an exit waits half its window before
//     the wallet publishes its own state: time for one of them to come back.
//   - A vault opened after the copy was made is missing altogether. Its key
//     follows from the wallet's seed (hdWallet.VaultKey) or, on the EVM chains, is
//     the wallet's own, so it's found again through the exchange (findVaults).
//
// A wallet with an account or a backup on the server sends its copy there
// before each step that can't be undone (saveSafe), so that copy is never
// behind.
//
// A lying exchange could say that an old state is the newest, as it could by
// not answering. A separate watchtower guards against that. The wallet also
// never hurries to publish a state it took over like this: it waits half the
// window for the exchange to do so (mayPublish).
//
// What an older copy doesn't get back: its History of the trades since, and
// limit orders placed since. Those are cancelled, because the wallet signs
// fills only for orders it knows (ordersMissed).

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
)

// ------------------------------------------------------------------ keys and secrets that can be found again

// stateSecret is the wallet's secret for a Bitcoin/Litecoin state. It
// follows from the vault's key, so a wallet that lost it can make it again;
// the exchange can't. A secret that was given up (with an offer that was
// dropped) must never be used again, so there are many for each state number:
// run is a random number each time the wallet opens the vault (its file may be
// an older copy, which doesn't know what was given up since), and try counts
// from 0 within it.
func stateSecret(key *btcec.PrivateKey, index int, run uint16, try int) []byte {
	return basics.MacOf(key.Serialize(), fmt.Sprintf("castlekeep-state-secret-1/%d/%d/%d", index, run, try))
}

// secrets makes a vault's new secrets.
type secrets struct {
	run     uint16
	started bool
	at, try int // the last one made
}

func (n *secrets) secret(key *btcec.PrivateKey, index int) []byte {
	if !n.started {
		n.run, n.started, n.at, n.try = binary.BigEndian.Uint16(basics.Random(2)), true, index, -1
	}
	if index > n.at {
		n.at, n.try = index, -1
	}
	n.try++
	return stateSecret(key, index, n.run, n.try)
}

// findTries is how many tries findSecret goes through: a state follows the
// first or second offer for it, unless something keeps going wrong.
const findTries = 4

// findSecret makes the secret behind hash again, or nil if it isn't one of
// stateSecret's (an older vault's). At most 262,144 tries: a moment.
func findSecret(key *btcec.PrivateKey, index int, hash []byte) []byte {
	for try := 0; try < findTries; try++ {
		for run := 0; run < 1<<16; run++ {
			if s := stateSecret(key, index, uint16(run), try); rules.SecretMatches(s, hash) {
				return s
			}
		}
	}
	return nil
}

// bookSeed is the seed of a quantum-resistant vault's one-time keys. It follows
// from the wallet's key and from things a wallet opened from an older copy can
// find out again: the contract, the exchange, its one-time key for the vault
// (which the contract records) and a number close to the vault's own.
//
// That number goes up with every vault (bookNumber), so no two of them have
// the same keys, whatever the exchange says its own key is: a one-time key
// that signs two messages gives itself away.
func (w *Wallet) bookSeed(we *WEth, contract string, number int64, exchKey []byte) []byte {
	what := fmt.Sprintf("castlekeep-pq-book-2/%s/%s/%d/", strings.ToLower(contract), strings.ToLower(we.exchAddr), number)
	return basics.MacOf(we.Key.Serialize(), what+string(w.AcctKey.Serialize())+string(exchKey)) // (another one at every exchange)
}

// OldBookSeed is how it was until 2026-12-29: by the exchange's key alone.
func OldBookSeed(key *btcec.PrivateKey, exchKey []byte) []byte {
	return basics.MacOf(key.Serialize(), "castlekeep-pq-book-1/"+string(exchKey))
}

// booksOff is how far a vault's number in bookSeed can be from the one it has
// on the contract: other people's deposits can come first, and deposits that
// didn't go through count too.
const booksOff = 8

// bookNumber is the number for the next vault's keys. next is the number that
// the contract gives out next.
func (we *WEth) bookNumber(next *big.Int) (int64, error) {
	if next.BitLen() > 62 {
		return 0, basics.UserErr("Couldn't read the contract.")
	}
	return max(next.Int64(), we.books+1), nil
}

// booksNear are the numbers vault id's keys can have, the likeliest first.
func booksNear(id *big.Int) []int64 {
	if id.BitLen() > 62 {
		return nil
	}
	out := []int64{id.Int64()}
	for i := int64(1); i <= booksOff; i++ {
		out = append(out, id.Int64()-i, id.Int64()+i)
	}
	return out
}

// findBook makes the one-time keys of our vault id on contract again. uk and
// ek are the two sides' keys that the contract has. nil: they aren't ours.
func (w *Wallet) findBook(we *WEth, contract string, id *big.Int, uk, ek []byte) *rules.PQBook {
	for i, n := range booksNear(id) {
		if b := rules.PQBookFrom(w.bookSeed(we, contract, n, ek), 0); bytes.Equal(uk, b.Key()) {
			we.books = max(we.books, n)
			return b
		}
		if i == 0 {
			if b := rules.PQBookFrom(OldBookSeed(we.Key, ek), 0); bytes.Equal(uk, b.Key()) {
				return b
			}
		}
	}
	return nil
}

// Looks is how sure the wallet is that it has a vault's newest state.
type Looks struct {
	Sure    bool // it does: the vault was opened in this run, or the exchange said so since
	looked  time.Time
	lookErr error
	holds   string    // why it doesn't publish its state, as last logged
	shown   time.Time // when it last asked whether the exchange needs to be shown its state (exchange/put_back.go)
	copied  bool      // the server's copy may hold a state that wasn't agreed after all (saveSafe)
	Behind  bool      // the file was from before the newest state; the wallet has caught up since
	taken   int       // the last state it took over from the exchange, plus 1 (0: none); saved
	offer   []byte    // an offer is out that the file doesn't know: the hash of our secret in it (letGo)
	ended   time.Time // when the chain was last asked whether another copy of the wallet settled it (settledSince)
	Blocked bool      // the wallet can neither finish that offer nor drop it: see settleOnly
	dropped time.Time // when dropLeft last tried
	secrets secrets   // for new states
}

// Seek: look for a vault at the exchange that the file doesn't have.
type Seek struct {
	Seeking  bool
	soughtAt time.Time
	seekErr  error
}

// ------------------------------------------------------------------ Bitcoin and Litecoin

// LookAgain is how long the wallet waits before it asks again, after an
// exchange that didn't answer.
var LookAgain = 10 * time.Second

// laterErr: this can't be told right now, but later it can.
type laterErr struct{ error }

func (e laterErr) Unwrap() error { return e.error }

func isLater(err error) bool {
	var l laterErr
	return errors.As(err, &l)
}

func tooOld(err error) bool { // an exchange from before this file
	var s basics.SaidErr
	return errors.As(err, &s) && s.Code == http.StatusNotFound
}

// catchUp makes sure the wallet has a vault's newest state. nil: it does.
// (w.mu held.)
func (w *Wallet) catchUp(wc *wChain, v *WVault) error {
	if v.Sure || v.Closed != "" || len(v.States) == 0 {
		return nil
	}
	w.spliceSeen(wc, v)
	have := v.Latest().Index
	for i, s := range v.States {
		if !s.Revoked {
			have = i // from the first one whose secret hasn't arrived
			break
		}
	}
	r, err := BTCHeld{w, wc, v}.lookUp(have)
	if tooOld(err) {
		v.Sure = true
		return nil
	} else if err != nil {
		return err
	}
	w.calledOff(wc, v, r)
	if err := w.TakeOver(wc, v, r); err != nil {
		return err
	}
	if v.Latest().Index == r.Index {
		v.offer = r.Offer
		if v.Wait == nil && w.swapStill(wc.ID, func(s *wSwap) bool { return rules.SecretMatches(v.Next, r.Offer) }) {
			v.offer = nil // the file does know this one (swapFinish)
		}
	}
	v.Sure = true
	w.settledSince(wc, v)
	return w.SaveNow()
}

// settledSince: a vault this copy of the wallet has as open was settled after
// the copy was made, or by another copy.
func (w *Wallet) settledSince(wc *wChain, v *WVault) bool {
	v.ended = time.Now()
	if v.Closed != "" {
		return false
	}
	tx := v.Def.SettleTx(v.Gen(), v.Latest())
	if !wc.C.IsSeen(tx) {
		return false
	}
	v.SettleTx, v.CloseTx, v.Closed = tx, tx, "settled"
	wc.Learn(tx)
	v.log("Settled: your share is back in your wallet")
	return true
}

// calledOff: the file is from the moment a trade was being agreed, and it was
// given up right after that (utxoAgree, when the server's copy couldn't be
// updated). The exchange has our secret for that state, which proves it:
// nobody else could know it. So the state is out of date, and publishing it
// would cost us the vault.
func (w *Wallet) calledOff(wc *wChain, v *WVault, r talk.LookResp) {
	n := len(v.States) - 1
	if v.Wait == nil || n < 1 || v.States[n].Index != r.Index+1 {
		return
	}
	for _, s := range r.Given {
		if v.States[n].Ends(rules.TheUser, s) {
			v.States, v.Wait, v.WaitWhy = v.States[:n:n], nil, ""
			v.Next, v.Offered, v.towerOffer = nil, false, false
			w.notify(wc.ID, "Your last trade here was called off after this copy of your wallet was made, so it didn't happen.")
			return
		}
	}
}

// TakeOver adds the states and vault outputs the exchange has and the wallet
// doesn't. Nothing changes unless all of it checks out.
func (w *Wallet) TakeOver(wc *wChain, v *WVault, r talk.LookResp) error {
	if len(v.States) > 0 && r.Index < v.Latest().Index {
		return nil // the wallet is ahead: its newest state isn't answered yet
	}
	bad := func(f string, a ...any) error {
		return basics.UserErr("The exchange's record of your vault doesn't check out: %s.", fmt.Sprintf(f, a...))
	}
	gens, states, wait := append([]*rules.Vgen(nil), v.Gens...), append([]*rules.Pstate(nil), v.States...), v.Wait
	for _, gr := range r.Gens {
		g, err := v.Def.NextGen(gens, gr, rules.TheExchange) // (rules/btc.go)
		if err != nil {
			return bad("%v", err)
		}
		if !wc.C.IsSeenID(g.VaultOut) || !wc.C.Pays(g.VaultOut, g.VaultAmt, v.Def.VaultScript(g.Num)) {
			return laterErr{basics.UserErr("Your vault's newest deposit isn't on the chain your wallet sees yet.")}
		}
		g.ExitSigU, g.RefundSigU = v.Def.SignGen(g, v.Key)
		gens = append(gens, g)
	}
	type late struct {
		s *rules.Pstate
		r []byte
	}
	var given []late
	from, looked := -1, 0
	for _, sr := range r.States {
		if sr.Index >= 0 && sr.Index < len(states) {
			s := states[sr.Index]
			if rules.SameState(s, sr) {
				if !s.Revoked && len(sr.RSecret) > 0 {
					given = append(given, late{s, sr.RSecret})
				}
				continue
			}
			if wait == nil || sr.Index != len(states)-1 {
				return bad("its state #%d isn't yours", sr.Index)
			}
			states, wait = states[:sr.Index], nil // ours was never finished
		}
		s, err := v.Def.NextState(gens, rules.StateAt(states, len(states)-1), sr)
		if err != nil {
			return bad("%v", err)
		}
		g := gens[s.Gen]
		if !v.Def.StateSigned(rules.TheUser, g, s, sr.UserSigE) {
			return bad("state #%d isn't signed by you", sr.Index)
		}
		s.ExchSigU, s.RSecret, s.USecret, s.Revoked = nil, nil, nil, false // these only once they check out
		if len(sr.RSecret) > 0 {
			given = append(given, late{s, sr.RSecret})
		}
		if s.Ends(rules.TheUser, v.Next) {
			s.USecret = v.Next
		}
		// The newest state's secret, and one from before buying capacity that
		// the exchange still has to get (finishSplice).
		if s.USecret == nil && (sr.Index == r.Index || !sr.Revoked && looked < 2) {
			s.USecret = findSecret(v.Key, s.Index, s.UHash)
			looked++
		}
		if sr.Index == r.Index {
			// Our own copy of it is only safe to publish if the secret in it
			// is ours, and nobody else's.
			if s.USecret != nil && v.Def.StateSigned(rules.TheExchange, g, s, sr.ExchSigU) {
				s.ExchSigU = sr.ExchSigU
			}
		}
		if from < 0 {
			from = s.Index
		}
		states = append(states, s)
	}
	if len(states) == 0 || states[len(states)-1].Index != r.Index {
		return bad("its newest state is missing")
	}
	if err := rules.WholeRecord(gens, states[len(states)-1]); err != nil {
		return bad("%v", err)
	}
	for _, x := range given {
		if !x.s.Ends(rules.TheExchange, x.r) {
			return bad("its secret for state #%d is wrong", x.s.Index)
		}
	}
	splice, err := nodes.TxLoad(r.Splice)
	if err != nil {
		return bad("its last deposit can't be read")
	}

	// All of it checks out.
	for _, x := range given {
		x.s.End(rules.TheExchange, x.r)
	}
	if from < 0 {
		return nil // nothing was missing
	}
	if v.Wait != nil && wait != nil {
		w.tradeDone(wc.ID, *wait) // the trade the file was waiting for did happen
	}
	w.swapMissed(wc.ID, states[from].UserSats)
	if len(gens) > len(v.Gens) {
		v.ExitSent = false
		if v.SpliceTx, v.SpliceFinished = splice, splice == nil; len(v.Gens) > 0 {
			v.log("The exchange added buying capacity")
		}
	}
	v.Gens, v.States, v.Splices = gens, states, nil
	v.Wait, v.WaitWhy, v.Next, v.Offered, v.towerOffer = nil, "", nil, false, false
	last := v.Latest()
	v.Behind, v.taken = true, last.Index+1
	for _, s := range states[from:] {
		v.log("State #%d: %s", s.Index, s.Label)
		if s != last && s.Gen == last.Gen && !s.Revoked {
			v.ExchFault = fmt.Sprintf("the exchange didn't hand over its secret for state #%d", s.Index)
		}
	}
	return nil
}

// swapMissed: the wallet's file has a swap whose selling side on this coin
// isn't signed, but the vault has moved on: user is the user's share right
// after the file's newest state there.
func (w *Wallet) swapMissed(chain string, user int64) {
	s := w.SwapOpen
	if s == nil {
		return
	}
	last, _, want := s.second()
	if last != chain {
		return
	}
	if user == want {
		w.tradeDone(chain, s.note(s.SellFirst))
	} else if s.half() { // it was given up, and the user told so
		w.halfHist(s)
	}
	w.SwapOpen = nil
}

// swapStill: the file has a swap whose selling side on this coin isn't signed
// yet, and the exchange still holds its offer for it (same). If it doesn't,
// the swap was given up after this copy was made: signing that side now would
// leave the vault waiting for an answer that never comes.
func (w *Wallet) swapStill(chain string, same func(s *wSwap) bool) bool {
	s := w.SwapOpen
	if s == nil {
		return false
	}
	if last, _, _ := s.second(); last != chain {
		return false
	}
	if same(s) {
		return true
	}
	w.SwapOpen = nil
	w.halfHist(s)
	w.notify(chain, "Only half of a swap happened: "+w.halfText(s))
	return false
}

// tookOver tells the user what catching up found, and ends what the file was
// in the middle of.
func (w *Wallet) tookOver(chain string, l Looks, stuck bool) {
	if l.Behind {
		msg := "This copy of your wallet was from before your last trades here. It has caught up with the exchange, but its History doesn't have those trades."
		if stuck {
			msg = "This copy of your wallet was from before your last trades here. " + settleOnly
		}
		w.notify(chain, msg)
		if b := w.Buys[chain]; b != nil && b.End == "" { // it may have been finished since
			w.buyEnd(chain, fmt.Sprintf("Buying %s in one step stopped: this copy of your wallet was from before your last trades. Look at what's in your vault before you buy again", basics.FmtCoin(b.Sats, w.tickerOf(chain))), false)
		}
	}
	w.ordersMissed(chain)
}

// ordersMissed cancels limit orders the wallet's file doesn't know: it was
// from before they were placed, and the wallet signs a fill only for an order
// it knows. (Nobody but the user can say whether an order is really theirs.)
func (w *Wallet) ordersMissed(chain string) {
	var b talk.BookResp
	if len(w.Asked) > 0 || w.Call("/v1/book", talk.BookReq{Chain: chain, Account: w.Account}, &b) != nil {
		return // signFills does the same when one of them fills
	}
	n := 0
	for _, m := range b.Mine {
		if w.Placed[m.ID] == nil && (m.Status == "open" || m.Status == "waiting") && w.Call("/v1/book/cancel", talk.CancelReq{Account: w.Account, OrderID: m.ID, Unknown: true}, nil) == nil {
			n++
		}
	}
	if n > 0 {
		w.notify(chain, fmt.Sprintf("This copy of your wallet was from before you placed %s here, so your wallet cancelled %s. Place %s again if you still want %s.",
			map[bool]string{true: "a limit order", false: fmt.Sprintf("%d limit orders", n)}[n == 1], itThem(n), itThem(n), itThem(n)))
	}
}

func itThem(n int) string { return map[bool]string{true: "it", false: "them"}[n == 1] }

// letGo drops an offer that was out when this copy was opened, and that the
// file knows nothing of: a trade that was interrupted. The exchange needs our
// secret in it for that. Giving it up is only safe if the trade wasn't
// finished, and only the watchtower can say so: if the wallet agreed to a
// newer state than the exchange speaks of, this vault can only be settled.
// (w.mu held.)
func (w *Wallet) letGo(wc *wChain, v *WVault) error {
	if v.offer == nil || v.Closed != "" {
		return nil
	}
	l, has := v.Latest(), false // whether the watchtower has the offered state
	if w.Tower != "" {
		if err := w.TowerSend(true); err != nil && !w.TowerAsked {
			return basics.UserErr("Your last trade here was interrupted, and your wallet needs your watchtower's answer before it goes on. Try again in a moment. (%v)", err)
		}
		for _, n := range w.TowerKnew {
			if n.Exit != v.Gen().ExitTx.TxHash().String() || n.Index <= l.Index {
				continue
			}
			if n.Agreed > l.Index+1 || n.Agreed == 0 && n.State != l.Utx.TxHash().String() {
				v.Blocked = true
			}
			has = true
		}
	}
	s := v.Next
	if !v.Blocked && !rules.SecretMatches(s, v.offer) {
		s = findSecret(v.Key, l.Index+1, v.offer)
	}
	v.offer = nil
	if v.Blocked = v.Blocked || s == nil; v.Blocked {
		w.notify(wc.ID, "This copy of your wallet was from before your last trade here, which was interrupted. "+settleOnly)
		return nil
	}
	v.Next, v.Offered, v.towerOffer = s, true, has
	return BTCHeld{w, wc, v}.drop() // (or the next request does it)
}

// settleOnly: the wallet has no secret for the newest state, so it can't
// give it up for a next one.
const settleOnly = "It can't trade in this vault any more: press Settle to get your share back, then lock your coins again."

// Stuck: see settleOnly.
func (v *WVault) Stuck() bool {
	return len(v.States) > 0 && v.Closed == "" && (v.Latest().USecret == nil || v.Blocked)
}

// ownWords are the watchtower's answers that carry this wallet's own marks.
func (w *Wallet) ownWords(all []talk.TowerNewest) (out []talk.TowerNewest) {
	for _, n := range all {
		for _, wc := range w.Chains {
			for _, v := range wc.Vaults() {
				for _, g := range v.Gens {
					if g.ExitTx.TxHash().String() != n.Exit {
						continue
					}
					if rules.OwnMarks(v.Key, n) {
						out = append(out, n)
					}
				}
			}
		}
	}
	return out
}

// MayPublish: is this state of ours certainly the newest? (After an exit
// request, before the wallet publishes it.)
func (w *Wallet) MayPublish(wc *wChain, v *WVault, g *rules.Vgen, l *rules.Pstate) bool {
	if l.ExchSigU == nil {
		return false // see settleOnly: the exchange or the watchtower publishes it
	}
	taken := v.taken == l.Index+1
	for _, n := range w.TowerKnew {
		if n.Exit != g.ExitTx.TxHash().String() {
			continue
		}
		if n.State != l.Utx.TxHash().String() && n.Index >= l.Index && v.maybeOff() {
			// The watchtower had this state before the file did (towerBefore). So
			// it was called off since, and our secret for it is given up.
			v.hold("Your watchtower has another state in place of the last one in this copy of your wallet, so your wallet leaves publishing to it")
			return false
		}
		if n.State == l.Utx.TxHash().String() || n.Index < l.Index && !taken || n.Index == l.Index && n.State == "" {
			return true
		}
		if n.Agreed > l.Index+1 { // our secret for this one may have been given up
			v.hold("Your watchtower has a newer state than this copy of your wallet, so your wallet leaves publishing to it")
			return false
		}
		// (Another one that was only offered: this one can still be published. If
		// nobody can say that the trade wasn't finished, half the window is for
		// the watchtower.)
	}
	if v.Sure && !taken {
		return true
	}
	if wc.C.Confs(g.ExitTx) >= max(1, v.Def.Delay/2) {
		return true
	}
	if taken {
		v.hold("Your wallet took state #%d over from the exchange after it was opened from an older copy. It gives the exchange up to %d blocks to publish that state before it does so itself", l.Index, v.Def.Delay/2)
		return false
	}
	v.hold("This copy of your wallet could be older than your last trade, and the exchange doesn't answer. Publishing an old state would cost you the vault, so your wallet waits up to %d blocks for the exchange before it publishes state #%d", v.Def.Delay/2, l.Index)
	return false
}

// unsure: a Bitcoin or Litecoin vault here may have a newer state than the
// file, so what the watchtower has matters.
func (w *Wallet) unsure() bool {
	for _, wc := range w.Chains {
		for _, v := range wc.Vaults() {
			if (!v.Sure || v.offer != nil) && v.Closed == "" {
				return true
			}
		}
	}
	return false
}

// hold logs why nothing is published, once.
func (v *WVault) hold(f string, a ...any) {
	if msg := fmt.Sprintf(f, a...); msg != v.holds {
		v.holds = msg
		v.log("%s", msg)
	}
}

// findVaults looks for open vaults at the exchange that this wallet's file
// doesn't have. (w.mu held.)
func (w *Wallet) findVaults(wc *wChain) error {
	if !wc.Seeking || wc.Vault != nil && wc.Vault.Closed == "" {
		return nil
	}
	if time.Since(wc.soughtAt) < LookAgain {
		return wc.seekErr
	}
	wc.seekErr = w.FindVault(wc)
	wc.soughtAt, wc.Seeking = time.Now(), wc.seekErr != nil
	return wc.seekErr
}

func (w *Wallet) FindVault(wc *wChain) error {
	var all talk.LookResp
	if err := w.Call("/v1/vault/look", talk.LookReq{Account: w.Account, Chain: wc.ID, Have: -1}, &all); tooOld(err) {
		return nil
	} else if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, v := range wc.Vaults() {
		known[v.ID] = true
	}
	var found []*WVault
	for _, id := range all.Vaults {
		if known[id] {
			continue
		}
		var r talk.LookResp
		if err := w.Call("/v1/vault/look", talk.LookReq{Account: w.Account, Chain: wc.ID, VaultID: id, Have: -1}, &r); err != nil {
			return err
		}
		v, err := w.VaultFrom(wc, id, r)
		if isLater(err) {
			return err
		}
		if err != nil {
			fmt.Printf("The exchange has a vault of yours on %s (%s) that this wallet can't open: %v\n", wc.Cfg.Info.Name, id, err)
			continue
		}
		found = append(found, v)
	}
	if len(found) == 0 {
		return nil
	}
	// There can be one that's being left and a newer one: that one last.
	left := map[*WVault]bool{}
	for _, v := range found {
		left[v] = wc.C.IsSeen(v.Gen().ExitTx)
	}
	sort.SliceStable(found, func(i, j int) bool { return left[found[i]] && !left[found[j]] })
	for _, v := range found {
		if wc.Vault != nil && !wc.Vault.over() {
			wc.Old = append(wc.Old, wc.Vault)
		}
		wc.Vault = v
		if left[v] {
			w.watch(wc, v) // it may be closed already, with the user's share still to come
		}
		if v.Closed == "" && w.settledSince(wc, v) {
			w.notify(wc.ID, fmt.Sprintf("This copy of your wallet was from before you opened a vault here that you have settled since. Your share of it, %s, is in your wallet.", basics.FmtCoin(v.Latest().UserSats, wc.Cfg.Info.Ticker)))
		} else if s := v.Published; s != nil && v.PublishedBy == "user" && s.UIdx >= 0 {
			w.notify(wc.ID, fmt.Sprintf("This copy of your wallet was from before you opened a vault here that you have left since. It collects your share of it by itself: %s.", basics.FmtCoin(s.UAmt, wc.Cfg.Info.Ticker)))
		} else {
			w.notify(wc.ID, foundAgain(v.Latest().UserSats, wc.Cfg.Info.Ticker))
		}
	}
	w.ordersMissed(wc.ID)
	return w.SaveNow()
}

func foundAgain(sats int64, ticker string) string {
	return fmt.Sprintf("This copy of your wallet was from before you opened your vault here. It has found it again: %s of it is yours.", basics.FmtCoin(sats, ticker))
}

// VaultFrom rebuilds a vault from the exchange's record of it, if its keys
// and addresses are the wallet's.
func (w *Wallet) VaultFrom(wc *wChain, id string, r talk.LookResp) (*WVault, error) {
	if r.Def == nil {
		return nil, errors.New("its keys are missing")
	}
	def, _, _, err := rules.VaultRec{Def: *r.Def}.Load()
	if err != nil {
		return nil, err
	}
	n, ok := wc.HD.NumberOf(def.UserPay)
	if !ok {
		return nil, errors.New("it doesn't pay to this wallet")
	}
	k := wc.HD.VaultKey(n)
	if def.Hidden {
		c, err := rules.PrivateChain(k)
		if err != nil || !bytes.Equal(c.Public(), def.UcRaw) {
			return nil, errors.New("its key isn't this wallet's")
		}
	} else if !bytes.Equal(basics.Xonly(k), def.User) {
		return nil, errors.New("its key isn't this wallet's")
	}
	for _, s := range [][]byte{def.UserAnchor, def.UserSweep} {
		if i, ok := wc.HD.NumberOf(s); !ok {
			return nil, errors.New("it doesn't pay to this wallet")
		} else if i > n {
			n = i
		}
	}
	if rules.UsualTerms(def.Delay, def.D2, wc.Cfg.ExitDelay, wc.Cfg.PenaltyDelay, def.ExchPay) != nil {
		return nil, errors.New("its rules aren't the usual ones")
	}
	v := &WVault{heldBase: heldBase{Looks: Looks{Sure: true}}, ID: id, Key: k, Def: def}
	if err := w.TakeOver(wc, v, r); err != nil {
		return nil, err
	}
	v.offer = r.Offer
	wc.HD.SkipTo(n)
	return v, nil
}

// ------------------------------------------------------------------ EVM chains

// ethCatchUp is catchUp for an EVM vault. An old state is only out of date
// there, never punished, but nothing new can be agreed after it.
func (w *Wallet) ethCatchUp(we *WEth, v *WEthVault) error {
	if v.Sure || v.Closed != "" {
		return nil
	}
	have := len(v.States) - 1
	r, err := EVMHeld{w, we, v}.lookUp(have)
	if basics.Refused(err) && have < 0 && strings.Contains(err.Error(), talk.UnknownVault) || tooOld(err) {
		v.Sure = true // not registered yet: ethRegister does that
		return nil
	} else if err != nil {
		return err
	}
	if err := w.ethTakeOver(we, v, r); err != nil {
		return err
	}
	v.expect(r.Fund)
	v.Sure = true
	if v.Wait == nil && !w.swapStill(we.id, func(s *wSwap) bool {
		_, off, _ := s.second()
		return off.Eth != nil && bytes.Equal(r.Offer, rules.OfferMark(off.Eth.Nonce, off.Eth.UserSats))
	}) && len(r.Offer) > 0 {
		v.Offered, v.copied = true, true
		w.DropNow(we.id)
	}
	return w.SaveNow()
}

func (w *Wallet) ethTakeOver(we *WEth, v *WEthVault, r talk.LookResp) error {
	have := len(v.States) - 1
	if r.Index <= have {
		return nil
	}
	bad := func(what string) error {
		return basics.UserErr("The exchange's record of your vault doesn't check out: %s.", what)
	}
	states, err := rules.NextEthStates(v.States, r.EVM) // (rules/evm.go)
	if err != nil {
		return bad(err.Error())
	}
	l := states[max(0, len(states)-1)]
	if l.Index != r.Index {
		return bad("its newest state is missing")
	}
	cv, err := we.Cv(v).ReadVaultID(v.ID)
	if err != nil {
		return laterErr{basics.UserErr("Your wallet couldn't read the %s. Try again in a moment.", nodes.ContractWord(we.id))}
	}
	if err := l.Split().Fits(cv); err != nil {
		return bad(err.Error())
	}
	if p := we.signs(v); !p.SignedBoth(l.Split(), l.UserSig, l.ExchSig) || !p.Signed(nodes.ForState, l.Split(), l.ExchSig) {
		return bad(fmt.Sprintf("state #%d isn't signed by both of you", l.Index))
	}
	v.unproven = v.unproven || len(states) > have+2 // only the newest one is checked
	missed := len(states) - have - 1
	if p := v.Wait; p != nil && p.Off.Nonce < len(states) && states[p.Off.Nonce].UserSats == p.Off.UserSats {
		w.tradeDone(we.id, p.Note) // only the exchange's answer was missing
		missed--
	}
	if missed > 0 {
		v.Behind = true
		w.swapMissed(we.id, states[have+1].UserSats)
	}
	v.Wait, v.States, v.Offered, v.OpenWhy = nil, states, false, ""
	for _, s := range states[have+1:] {
		v.log("State #%d: %s", s.Index, s.Label)
	}
	return nil
}

// EthFind looks for an open vault at the exchange that this wallet's file
// doesn't have, and checks it on the contract. (w.mu held.)
func (w *Wallet) EthFind(we *WEth) error {
	if !we.Seeking || we.Vault != nil && we.Vault.Closed == "" {
		return nil
	}
	if (we.C.Contract == "" || we.C.Public && !we.Checked) && !we.olderReady(false) {
		return nil // not ready to look yet
	}
	if time.Since(we.soughtAt) < LookAgain {
		return we.seekErr
	}
	we.seekErr = w.ethFindVault(we)
	we.soughtAt, we.Seeking = time.Now(), we.seekErr != nil
	return we.seekErr
}

// olderReady: the contract before this one is known, and it's the real one.
func (we *WEth) olderReady(pq bool) bool {
	o := we.C.Older
	if pq {
		o = we.Q.Older
	}
	return o != nil && o.Contract != "" && (!we.C.Public || o.CodeOK(o.Contract))
}

func (w *Wallet) ethFindVault(we *WEth) error {
	// A payment from this address that waits for a block can be a deposit
	// that nobody can see yet.
	if n, err := we.C.InLine(we.Addr); err != nil || n > 0 {
		return laterErr{basics.UserErr("Your wallet is still looking for your vaults: a payment of yours is waiting for a block. Try again in a moment.")}
	}
	var all talk.LookResp
	for i := 0; i < 8; i++ { // (the exchange looks at some of the contract's vaults each time)
		all = talk.LookResp{}
		if err := w.Call("/v1/vault/look", talk.LookReq{Account: w.Account, Chain: we.id, Have: -1, Owner: we.Addr}, &all); tooOld(err) {
			return nil
		} else if err != nil {
			return err
		}
		if !all.More || len(all.Vaults)+len(all.New) > 0 {
			break
		}
	}
	if len(all.Vaults)+len(all.New) == 0 && !all.More {
		return nil
	}
	if we.exchAddr == "" {
		var info talk.EthInfoResp
		if err := w.Call("/v1/eth/info", talk.EthChainReq{Chain: we.id}, &info); err != nil {
			return err
		}
		if !we.C.AddrOK(info.ExchAddr) {
			return basics.UserErr("The exchange's address on %s doesn't look right.", nodes.EVMName(we.id))
		}
		we.exchAddr = info.ExchAddr
	}
	for i, key := range append(all.Vaults, all.New...) {
		pq, id, ok := rules.ParseEthVault(we.id, key)
		if !ok || we.Vault != nil && we.Vault.Key() == key {
			continue
		}
		ready := we.C.Contract != "" && (!we.C.Public || we.Checked)
		if nodes.OnOldContract(id) && we.C.Older != nil {
			ready = we.olderReady(pq)
		} else if pq {
			ready = we.pqReady()
		}
		if !ready {
			return laterErr{basics.UserErr("Your wallet is still looking for your vaults. Try again in a moment.")}
		}
		r := talk.LookResp{Index: -1}
		if i < len(all.Vaults) {
			if err := w.Call("/v1/vault/look", talk.LookReq{Account: w.Account, Chain: we.id, VaultID: key, Have: -1}, &r); err != nil {
				return err
			}
		}
		v, sats, err := w.ethVaultFrom(we, pq, id, r)
		if isLater(err) {
			return err
		}
		if err != nil {
			fmt.Printf("The exchange has a vault of yours on %s (#%s) that this wallet can't open: %v\n", nodes.EVMName(we.id), nodes.VaultName(id), err)
			continue
		}
		we.Vault = v
		w.ordersMissed(we.id)
		w.notify(we.id, foundAgain(sats, we.ticker))
		return w.SaveNow()
	}
	if all.More {
		return laterErr{basics.UserErr("Your wallet is still looking for your vaults. Try again in a moment.")}
	}
	return nil
}

// ethVaultFrom also says how much of the vault is the user's.
func (w *Wallet) ethVaultFrom(we *WEth, pq bool, id *big.Int, r talk.LookResp) (*WEthVault, int64, error) {
	v := &WEthVault{heldBase: heldBase{Looks: Looks{Sure: true}}, ID: id, UserLast: -1, OpenTx: "found", mined: true}
	c := we.C.At(id)
	if pq {
		c = we.Q.At(id)
	}
	cv, err := c.ReadVaultID(id)
	switch {
	case err != nil:
		return nil, 0, laterErr{basics.UserErr("Your wallet couldn't read the %s. Try again in a moment.", nodes.ContractWord(we.id))}
	case cv.Closed || !rules.Between(cv, we.Addr, we.exchAddr):
		return nil, 0, errors.New("it isn't this wallet's, or it has closed")
	}
	if pq {
		uk, ek, err := c.ReadKeys(id)
		if err != nil {
			return nil, 0, laterErr{basics.UserErr("Your wallet couldn't read the %s. Try again in a moment.", nodes.ContractWord(we.id))}
		}
		v.PQ = &rules.PQSide{TheirKey: ek, TheirMax: -1}
		if len(r.Exch) == 0 || bytes.Equal(ek, r.Exch) {
			v.PQ.Book = w.findBook(we, c.Contract, id, uk, ek)
		}
		if v.PQ.Book == nil {
			return nil, 0, errors.New("its one-time keys aren't this wallet's")
		}
	}
	if err := w.ethTakeOver(we, v, r); err != nil || len(v.States) == 0 {
		return v, cv.UserDep, err // (not registered yet: ethRegister does that)
	}
	v.expect(r.Fund)
	return v, v.Latest().UserSats, nil
}

// expect: the exchange has sent buying capacity which this copy never asked
// for (or it asked for another amount, which came to nothing). The next state
// adds it once it's on the chain, if the exchange can show that the wallet did
// ask (ethCapacityAgree).
func (v *WEthVault) expect(fund int64) {
	if fund > 0 && (!v.CapPending || v.CapSats != fund) && v.ExchFault == "" {
		v.CapPending, v.CapUnsure, v.CapSats, v.CapFor = true, false, fund, -1
	}
}

// moreCoins: after catching up, the vault on the chain can hold buying
// capacity that isn't in a state yet, which this copy never asked for.
func (v *WEthVault) moreCoins(onChain int64) {
	if v.Behind && !v.CapPending && v.ExchFault == "" && v.Wait == nil && len(v.States) > 0 && onChain > v.lockedNow() {
		v.CapPending, v.CapUnsure, v.CapSats, v.CapFor = true, false, onChain-v.lockedNow(), -1
	}
}

// ------------------------------------------------------------------ the server's copy

// SaveSafe saves the wallet's file and, for a wallet with an account or a
// backup on the server, brings that copy up to date as well: the next step
// can't be undone, and a wallet opened from an older copy would not know of
// it. An error means it may not go on. (w.mu held.)
func (w *Wallet) SaveSafe() error {
	if err := w.SaveNow(); err != nil {
		return err
	}
	f := w.First()
	b := f.KeptCopy
	if b == nil || f.LastSaved == nil || b.paused && strings.Contains(b.err, "no backup under") {
		return nil
	}
	switch {
	case b.paused && b.err == "":
		return basics.UserErr("This wallet is signing out.")
	case b.paused:
		return basics.UserErr("Your wallet is in use somewhere else, so this copy has stopped: %s", b.err)
	}
	b.line.Lock()
	defer b.line.Unlock()
	if bytes.Equal(b.sent, f.LastSaved) {
		return nil
	}
	b.turn++ // what the sender in the background has is older now: it drops it
	data := f.LastSaved
	if err := askTwice(func() error { return b.put(data, false) }); err != nil {
		if b.failed(err); !b.paused {
			b.data = data
			f.backupKick()
		}
		return basics.UserErr("The copy of your wallet on the server couldn't be brought up to date, so nothing was handed over. Try again in a moment. (%v)", err)
	}
	b.last, b.err, b.sent, b.data = time.Now(), "", data, nil
	return nil
}
