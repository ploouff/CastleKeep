package main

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
//     follows from the wallet's seed (hdWallet.vaultKey) or, on the EVM chains, is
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
	http "castlekeep-console/nethttp"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/wire"
)

// LookReq asks for what the wallet may be missing: the newest state of a
// vault and everything since state number Have, or (without a VaultID) the
// account's open vaults on a coin.
type LookReq struct {
	Account, Chain string
	VaultID        string `json:",omitempty"`
	Have           int    // the wallet's newest state, -1 for none
	Gens           int    // how many vault outputs it knows (Bitcoin and Litecoin)
	Owner          string `json:",omitempty"` // the wallet's EVM address, to find vaults the exchange hasn't registered
}

type LookResp struct {
	Vaults []string `json:",omitempty"` // without a VaultID: the open ones, and closed ones with a share still to collect (shareWaits)
	Index  int      // the vault's newest state, -1 for none
	// Bitcoin and Litecoin
	Def    *defRec    `json:",omitempty"` // the vault's keys and addresses (Have = -1)
	Gens   []genRec   `json:",omitempty"` // the vault outputs the wallet doesn't know
	States []stateRec `json:",omitempty"` // from state Have on
	Splice string     `json:",omitempty"` // the last buying capacity, if the old state's secrets aren't swapped yet
	Offer  []byte     `json:",omitempty"` // the hash of the wallet's secret in an offer that is still out (EVM: offerMark)
	Given  [][]byte   `json:",omitempty"` // the wallet's secrets in offers it gave up after the newest state
	// EVM chains
	New  []string      `json:",omitempty"` // without a VaultID: open vaults of Owner with this exchange that aren't registered yet
	More bool          `json:",omitempty"` // there are more to look at: ask again
	EVM  []ethStateRec `json:",omitempty"`
	Fund int64         `json:",omitempty"` // buying capacity the exchange has sent to this vault that isn't in a state yet
	Exch []byte        `json:",omitempty"` // a quantum-resistant vault: the exchange's one-time key
	// The exchange was put back from an older copy and asks what the wallet has (app_put_back.go)
	PutBack bool `json:",omitempty"`
}

// ------------------------------------------------------------------ the exchange's side

func (x *Exchange) lookVault(r LookReq) (LookResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if isEVM(r.Chain) || r.Chain == "" {
		return x.lookEVM(r)
	}
	xc := x.chains[r.Chain]
	if xc == nil {
		return LookResp{}, userErr("Unknown chain.")
	}
	if xc.mode == "offline" {
		return LookResp{}, userErr("The exchange is offline.")
	}
	if r.VaultID == "" {
		out := LookResp{Index: -1}
		for _, v := range x.vaults {
			if v.account == r.Account && v.chain == r.Chain && v.opened && len(v.states) > 0 && (v.closed == "" && !xc.c.unknownID(v.gens[0].vaultOut.Hash) || v.shareWaits(xc.c)) {
				out.Vaults = append(out.Vaults, v.id)
			}
		}
		sort.Strings(out.Vaults)
		return out, nil
	}
	v, _, err := x.vault(r.VaultID)
	if err != nil {
		return LookResp{}, err
	}
	if v.account != r.Account || v.chain != r.Chain || !v.opened || len(v.states) == 0 {
		return LookResp{}, userErr(unknownVault)
	}
	rec := saveVault(v.def, v.gens, v.states)
	out := LookResp{Index: v.latest().Index, PutBack: v.putBack}
	if r.Have < 0 {
		out.Def = &rec.Def
	}
	if r.Gens >= 0 && r.Gens < len(rec.Gens) {
		out.Gens = rec.Gens[r.Gens:]
	}
	for i := max(r.Have, 0); i < len(rec.States); i++ {
		s := rec.States[i]
		if !s.Revoked {
			s.RSecret = nil // ours until a newer state replaces it
		}
		s.USecret = nil
		out.States = append(out.States, s)
	}
	if v.spliceTx != nil && !v.spliceFinished {
		out.Splice = txRec(v.spliceTx)
	}
	if p := v.pend; p != nil && p.kind == "order" {
		out.Offer = p.st.uHash
	}
	for _, s := range v.dropped {
		if s.Index == out.Index+1 {
			out.Given = append(out.Given, s.uSecret)
		}
	}
	return out, nil
}

func (x *Exchange) lookEVM(r LookReq) (LookResp, error) {
	xe, err := x.evmc(r.Chain)
	if err != nil {
		return LookResp{}, err
	}
	if xe.mode == "offline" {
		return LookResp{}, userErr("The exchange is offline.")
	}
	out := LookResp{Index: -1}
	if r.VaultID == "" {
		for id, v := range xe.vaults {
			if v.account == r.Account && !v.closed && len(v.states) > 0 {
				out.Vaults = append(out.Vaults, id)
			}
		}
		sort.Strings(out.Vaults)
		if r.Owner != "" {
			out.New, out.More, err = xe.lookOwned(r.Owner)
		}
		return out, err
	}
	v := xe.vaults[r.VaultID]
	if v == nil || v.account != r.Account {
		return LookResp{}, userErr(unknownVault)
	}
	out.PutBack = v.putBack
	if v.pq != nil {
		out.Exch = v.pq.book.Key()
	}
	if len(v.states) > 0 {
		out.Index = v.latest().Index
		if from := max(r.Have, 0); from < len(v.states) {
			out.EVM = wEthStateRecs(v.states[from:])
		}
	}
	if v.pend != nil && (v.pend.kind == "fund" || v.pend.kind == "capacity") {
		out.Fund = v.fundAmt
	}
	if v.pend != nil && v.pend.kind == "order" {
		out.Offer = offerMark(v.pend.st.Index, v.pend.st.UserSats)
	}
	return out, nil
}

// offerMark says which split of an EVM vault an offer is for.
func offerMark(index int, user int64) []byte { return []byte(fmt.Sprintf("%d/%d", index, user)) }

// ownedMost is how many vaults one request makes the exchange look at.
var ownedMost = 25

// lookOwned finds a wallet's vaults with this exchange in the contracts that
// the exchange hasn't registered: their wallet stopped before it could.
func (xe *xEth) lookOwned(owner string) (keys []string, more bool, err error) {
	if xe.c.sol != nil {
		vaults, err := xe.c.solOwned(map[int]string{8: owner, 40: xe.addr})
		if err != nil {
			return nil, false, userErr("The exchange couldn't read its Solana node. Try again in a moment.")
		}
		for at, v := range vaults {
			key := solVaultID(at, v.Opened).String()
			if have := xe.vaults[key]; v.Status != 0 || have != nil && (len(have.states) > 0 || have.closed) {
				continue
			}
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if len(keys) > ownedMost {
			keys, more = keys[:ownedMost], true
		}
		return keys, more, nil
	}
	if more, err = xe.scanOwners(); err != nil {
		return nil, false, userErr("The exchange couldn't read the %s. Try again in a moment.", contractWord(xe.id))
	}
	for key, user := range xe.owners {
		if v := xe.vaults[key]; !strings.EqualFold(user, owner) || v != nil && (len(v.states) > 0 || v.closed) {
			continue // (without a state its wallet stopped in the middle of registering it)
		}
		pq, id, _ := parseEthVault(xe.id, key)
		cv, err := map[bool]*EthEngine{false: xe.c, true: xe.q}[pq].at(id).readVaultID(id)
		if err != nil {
			return nil, false, userErr("The exchange couldn't read the %s. Try again in a moment.", contractWord(xe.id))
		}
		if cv.closed {
			delete(xe.owners, key)
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, more, nil
}

// ownersBack is how far the exchange goes back over what it had looked at
// before it stopped: a public network can still change its last few blocks.
var ownersBack = int64(50)

// scanOwners reads whose the vaults in the contracts are, from where it got
// to (up to ownedMost in each at a time). The exchange also does it by itself
// now and then, and saves how far it got, so a wallet that asks doesn't wait
// for every vault anyone ever opened. more: it isn't at the end yet.
func (xe *xEth) scanOwners() (more bool, err error) {
	xe.scanned = time.Now()
	if xe.owners == nil {
		xe.owners, xe.ownersAt = map[string]string{}, map[string]int64{}
	}
	if xe.goBack {
		for k, n := range xe.ownersAt {
			least := int64(0)
			if n >= firstVault {
				least = firstVault
			}
			xe.ownersAt[k] = max(least, n-ownersBack)
		}
		xe.goBack = false
	}
	for _, where := range []struct {
		c     *EthEngine
		pq    bool
		first int64
	}{{xe.c, false, firstVault}, {xe.q, true, firstVault}, {xe.c.older, false, 0}, {xe.q.older, true, 0}} {
		c, pq := where.c, where.pq
		if c == nil || c.contract == "" {
			continue
		}
		at := strings.ToLower(c.contract)
		if xe.ownersAt[at] == 0 && !c.dollars {
			xe.ownersAt[at] = where.first
		}
		b, err := c.ethCall(calldata("nextId()"))
		if err != nil || len(b) < 32 {
			return false, errOwners
		}
		next := new(big.Int).SetBytes(b[:32]).Int64()
		for n := 0; xe.ownersAt[at] < next; n++ {
			if n == ownedMost {
				more = true
				break
			}
			id := big.NewInt(xe.ownersAt[at])
			cv, err := c.readVaultID(id)
			if err != nil || hexBig(cv.user).Sign() == 0 { // (a public node can be a block behind the one that knew the number)
				return false, errOwners
			}
			if strings.EqualFold(cv.exchange, xe.addr) && !cv.closed {
				xe.owners[ethVaultKey(pq, id)] = cv.user
			}
			xe.ownersAt[at]++
		}
	}
	return more, nil
}

var errOwners = errors.New("couldn't read the vaults in the contract")

// ownersSave and ownersLoad: what scanOwners found, in the exchange's file.
func (xe *xEth) ownersSave() (owners map[string]string, at map[string]int64) {
	for key, user := range xe.owners {
		if v := xe.vaults[key]; v == nil || len(v.states) == 0 && !v.closed {
			if owners == nil {
				owners = map[string]string{}
			}
			owners[key] = user
		}
	}
	return owners, maps.Clone(xe.ownersAt)
}

func (xe *xEth) ownersLoad(owners map[string]string, at map[string]int64) {
	if len(at) == 0 {
		return
	}
	xe.owners, xe.ownersAt = map[string]string{}, map[string]int64{}
	for k, v := range owners {
		xe.owners[k] = v
	}
	for k, n := range at {
		xe.ownersAt[k] = n
	}
	xe.goBack = true
}

// isSeenID: the node knows the transaction that made this output.
func (c *chainConn) isSeenID(op wire.OutPoint) bool {
	_, ok := c.seen(op.Hash)
	return ok
}

// shareWaits: the user closed this vault by publishing a state, and nobody has
// collected their delayed share of it yet. A copy from before the vault was
// opened has to hear of it to do that.
func (v *xVault) shareWaits(c *chainConn) bool {
	s := v.published
	return v.closed == "published" && v.publishedBy == "user" && s != nil && s.uIdx >= 0 && v.sweepKind == "" && !c.spent(s.uOut())
}

// ------------------------------------------------------------------ keys and secrets that can be found again

// stateSecret is the wallet's secret for a Bitcoin/Litecoin state. It
// follows from the vault's key, so a wallet that lost it can make it again;
// the exchange can't. A secret that was given up (with an offer that was
// dropped) must never be used again, so there are many for each state number:
// run is a random number each time the wallet opens the vault (its file may be
// an older copy, which doesn't know what was given up since), and try counts
// from 0 within it.
func stateSecret(key *btcec.PrivateKey, index int, run uint16, try int) []byte {
	m := hmac.New(sha256.New, key.Serialize())
	fmt.Fprintf(m, "castlekeep-state-secret-1/%d/%d/%d", index, run, try)
	return m.Sum(nil)
}

// secrets makes a vault's new secrets.
type secrets struct {
	run     uint16
	started bool
	at, try int // the last one made
}

func (n *secrets) secret(key *btcec.PrivateKey, index int) []byte {
	if !n.started {
		b := make([]byte, 2)
		if _, err := rand.Read(b); err != nil {
			panic(err)
		}
		n.run, n.started, n.at, n.try = binary.BigEndian.Uint16(b), true, index, -1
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
			if s := stateSecret(key, index, uint16(run), try); secretMatches(s, hash) {
				return s
			}
		}
	}
	return nil
}

// vaultKey is the key for a vault whose payout address is the wallet's
// number n (each vault gets a new one).
func (h *hdWallet) vaultKey(n uint32) *btcec.PrivateKey {
	m := hmac.New(sha256.New, h.seed)
	fmt.Fprintf(m, "castlekeep-vault-key-1/%d", n)
	k, _ := btcec.PrivKeyFromBytes(m.Sum(nil))
	return k
}

// skipTo notes that the wallet's address number i, and those before it, were
// handed out already.
func (h *hdWallet) skipTo(i uint32) {
	if i >= h.next {
		h.next = i + 1
		h.extend()
	}
	if h.recv == int(i) {
		h.recv = -1
	}
}

// numberOf finds an address of ours, also one handed out well after this
// file was saved.
func (h *hdWallet) numberOf(script []byte) (uint32, bool) {
	for i := uint32(0); i < h.next+10*hdLookahead; i++ {
		if bytes.Equal(h.script(i), script) {
			return i, true
		}
	}
	return 0, false
}

// bookSeed is the seed of a quantum-resistant vault's one-time keys. It follows
// from the wallet's key and from things a wallet opened from an older copy can
// find out again: the contract, the exchange, its one-time key for the vault
// (which the contract records) and a number close to the vault's own.
//
// That number goes up with every vault (bookNumber), so no two of them have
// the same keys, whatever the exchange says its own key is: a one-time key
// that signs two messages gives itself away.
func (w *Wallet) bookSeed(we *wEth, contract string, number int64, exchKey []byte) []byte {
	m := hmac.New(sha256.New, we.key.Serialize())
	fmt.Fprintf(m, "castlekeep-pq-book-2/%s/%s/%d/", strings.ToLower(contract), strings.ToLower(we.exchAddr), number)
	m.Write(w.acctKey.Serialize()) // (another one at every exchange)
	m.Write(exchKey)
	return m.Sum(nil)
}

// oldBookSeed is how it was until 2026-12-29: by the exchange's key alone.
func oldBookSeed(key *btcec.PrivateKey, exchKey []byte) []byte {
	m := hmac.New(sha256.New, key.Serialize())
	m.Write([]byte("castlekeep-pq-book-1/"))
	m.Write(exchKey)
	return m.Sum(nil)
}

// booksOff is how far a vault's number in bookSeed can be from the one it has
// on the contract: other people's deposits can come first, and deposits that
// didn't go through count too.
const booksOff = 8

// bookNumber is the number for the next vault's keys. next is the number that
// the contract gives out next.
func (we *wEth) bookNumber(next *big.Int) (int64, error) {
	if next.BitLen() > 62 {
		return 0, userErr("Couldn't read the contract.")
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
func (w *Wallet) findBook(we *wEth, contract string, id *big.Int, uk, ek []byte) *pqBook {
	for i, n := range booksNear(id) {
		if b := pqBookFrom(w.bookSeed(we, contract, n, ek), 0); bytes.Equal(uk, b.Key()) {
			we.books = max(we.books, n)
			return b
		}
		if i == 0 {
			if b := pqBookFrom(oldBookSeed(we.key, ek), 0); bytes.Equal(uk, b.Key()) {
				return b
			}
		}
	}
	return nil
}

// looks is how sure the wallet is that it has a vault's newest state.
type looks struct {
	sure    bool // it does: the vault was opened in this run, or the exchange said so since
	looked  time.Time
	lookErr error
	held    string    // why it doesn't publish its state, as last logged
	shown   time.Time // when it last asked whether the exchange needs to be shown its state (app_put_back.go)
	copied  bool      // the server's copy may hold a state that wasn't agreed after all (saveSafe)
	behind  bool      // the file was from before the newest state; the wallet has caught up since
	taken   int       // the last state it took over from the exchange, plus 1 (0: none); saved
	offer   []byte    // an offer is out that the file doesn't know: the hash of our secret in it (letGo)
	ended   time.Time // when the chain was last asked whether another copy of the wallet settled it (settledSince)
	blocked bool      // the wallet can neither finish that offer nor drop it: see settleOnly
	dropped time.Time // when dropLeft last tried
	secrets secrets   // for new states
}

// seek: look for a vault at the exchange that the file doesn't have.
type seek struct {
	seeking  bool
	soughtAt time.Time
	seekErr  error
}

// ------------------------------------------------------------------ Bitcoin and Litecoin

// lookAgain is how long the wallet waits before it asks again, after an
// exchange that didn't answer.
var lookAgain = 10 * time.Second

// laterErr: this can't be told right now, but later it can.
type laterErr struct{ error }

func (e laterErr) Unwrap() error { return e.error }

func isLater(err error) bool {
	var l laterErr
	return errors.As(err, &l)
}

// unknownVault: the exchange hasn't registered it. (Any other no, such as
// "offline" or "your clock is off", says nothing about the vault.)
const unknownVault = "Unknown vault."

func tooOld(err error) bool { // an exchange from before this file
	var s saidErr
	return errors.As(err, &s) && s.code == http.StatusNotFound
}

// catchUp makes sure the wallet has a vault's newest state. nil: it does.
// (w.mu held.)
func (w *Wallet) catchUp(wc *wChain, v *wVault) error {
	if v.sure || v.closed != "" || len(v.states) == 0 {
		return nil
	}
	w.spliceSeen(wc, v)
	have := v.latest().Index
	for i, s := range v.states {
		if !s.revoked {
			have = i // from the first one whose secret hasn't arrived
			break
		}
	}
	var r LookResp
	if err := w.call("/v1/vault/look", LookReq{Account: w.Account, Chain: wc.id, VaultID: v.id, Have: have, Gens: len(v.gens)}, &r); tooOld(err) {
		v.sure = true
		return nil
	} else if err != nil {
		return err
	}
	w.calledOff(wc, v, r)
	if err := w.takeOver(wc, v, r); err != nil {
		return err
	}
	if v.latest().Index == r.Index {
		v.offer = r.Offer
		if v.wait == nil && w.swapStill(wc.id, func(s *wSwap) bool { return secretMatches(v.next, r.Offer) }) {
			v.offer = nil // the file does know this one (swapFinish)
		}
	}
	v.sure = true
	w.settledSince(wc, v)
	return w.saveNow()
}

// settledSince: a vault this copy of the wallet has as open was settled after
// the copy was made, or by another copy.
func (w *Wallet) settledSince(wc *wChain, v *wVault) bool {
	v.ended = time.Now()
	if v.closed != "" {
		return false
	}
	tx := v.def.settleTx(v.gen(), v.latest())
	if !wc.c.isSeen(tx) {
		return false
	}
	v.settleTx, v.closeTx, v.closed = tx, tx, "settled"
	wc.learn(tx)
	v.log("Settled: your share is back in your wallet")
	return true
}

// calledOff: the file is from the moment a trade was being agreed, and it was
// given up right after that (utxoAgree, when the server's copy couldn't be
// updated). The exchange has our secret for that state, which proves it:
// nobody else could know it. So the state is out of date, and publishing it
// would cost us the vault.
func (w *Wallet) calledOff(wc *wChain, v *wVault, r LookResp) {
	n := len(v.states) - 1
	if v.wait == nil || n < 1 || v.states[n].Index != r.Index+1 {
		return
	}
	for _, s := range r.Given {
		if secretMatches(s, v.states[n].uHash) {
			v.states, v.wait, v.waitWhy = v.states[:n:n], nil, ""
			v.next, v.offered, v.towerOffer = nil, false, false
			w.notify(wc.id, "Your last trade here was called off after this copy of your wallet was made, so it didn't happen.")
			return
		}
	}
}

func sameState(s *pstate, r stateRec) bool {
	return s.Index == r.Index && s.Gen == r.Gen && s.UserSats == r.UserSats && s.ExchSats == r.ExchSats &&
		bytes.Equal(s.rHash, r.RHash) && bytes.Equal(s.uHash, r.UHash)
}

// takeOver adds the states and vault outputs the exchange has and the wallet
// doesn't. Nothing changes unless all of it checks out.
func (w *Wallet) takeOver(wc *wChain, v *wVault, r LookResp) error {
	if len(v.states) > 0 && r.Index < v.latest().Index {
		return nil // the wallet is ahead: its newest state isn't answered yet
	}
	bad := func(f string, a ...any) error {
		return userErr("The exchange's record of your vault doesn't check out: %s.", fmt.Sprintf(f, a...))
	}
	gens, states, wait := append([]*vgen(nil), v.gens...), append([]*pstate(nil), v.states...), v.wait
	for _, gr := range r.Gens {
		i := len(gens)
		if gr.Amt <= 0 || gr.UserDep < 0 || gr.ExchDep < 0 || gr.UserDep+gr.ExchDep != gr.Amt {
			return bad("deposits that don't add up")
		}
		// The first deposit is all the user's, and the exchange adds to it later.
		// The pay-back goes by this, and we're about to sign one.
		if i == 0 && gr.ExchDep != 0 || i > 0 && gr.UserDep != gens[i-1].userDep {
			return bad("it says the deposit was its own")
		}
		g := v.def.loadGen(i, gr)
		vp, rp := v.def.vaultPath(g), v.def.refundPath(g)
		if !vp.exchOK(g.exitTx, g.exitSigX) || !rp.exchOK(g.refundTx, g.refundSigX) {
			return bad("its signature on the exit request is wrong")
		}
		if !wc.c.isSeenID(g.vaultOut) || !wc.c.pays(g.vaultOut, g.vaultAmt, v.def.vaultScript(i)) {
			return laterErr{userErr("Your vault's newest deposit isn't on the chain your wallet sees yet.")}
		}
		g.exitSigU, g.refundSigU = vp.sign(g.exitTx, v.key), rp.sign(g.refundTx, v.key)
		gens = append(gens, g)
	}
	type late struct {
		s *pstate
		r []byte
	}
	var given []late
	from, looked := -1, 0
	for _, sr := range r.States {
		if sr.Index >= 0 && sr.Index < len(states) {
			s := states[sr.Index]
			if sameState(s, sr) {
				if !s.revoked && len(sr.RSecret) > 0 {
					given = append(given, late{s, sr.RSecret})
				}
				continue
			}
			if wait == nil || sr.Index != len(states)-1 {
				return bad("its state #%d isn't yours", sr.Index)
			}
			states, wait = states[:sr.Index], nil // ours was never finished
		}
		if sr.Index != len(states) || sr.Gen < 0 || sr.Gen >= len(gens) {
			return bad("a state is missing")
		}
		if n := len(states); n == 0 && sr.Gen != 0 || n > 0 && sr.Gen != states[n-1].Gen && sr.Gen != states[n-1].Gen+1 {
			return bad("a deposit without a balance")
		}
		g := gens[sr.Gen]
		s, err := v.def.buildState(g, sr.Index, sr.Gen, sr.Label, sr.UserSats, sr.ExchSats, sr.RHash, sr.UHash)
		if err != nil {
			return bad("%v", err)
		}
		sp := v.def.statePath(g)
		if !sp.userOK(s.etx, sr.UserSigE) {
			return bad("state #%d isn't signed by you", sr.Index)
		}
		s.userSigE = sr.UserSigE
		if len(sr.RSecret) > 0 {
			given = append(given, late{s, sr.RSecret})
		}
		if secretMatches(v.next, s.uHash) {
			s.uSecret = v.next
		}
		// The newest state's secret, and one from before buying capacity that
		// the exchange still has to get (finishSplice).
		if s.uSecret == nil && (sr.Index == r.Index || !sr.Revoked && looked < 2) {
			s.uSecret = findSecret(v.key, s.Index, s.uHash)
			looked++
		}
		if sr.Index == r.Index {
			// Our own copy of it is only safe to publish if the secret in it
			// is ours, and nobody else's.
			if s.uSecret != nil && sp.exchOK(s.utx, sr.ExchSigU) {
				s.exchSigU = sr.ExchSigU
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
	// Every deposit comes with a balance that we signed. One without could be
	// anything: we'd ask for our exit from it, and trade on nothing.
	if states[len(states)-1].Gen != len(gens)-1 {
		return bad("a deposit without a balance")
	}
	for _, x := range given {
		if !secretMatches(x.r, x.s.rHash) {
			return bad("its secret for state #%d is wrong", x.s.Index)
		}
	}
	splice, err := txLoad(r.Splice)
	if err != nil {
		return bad("its last deposit can't be read")
	}

	// All of it checks out.
	for _, x := range given {
		x.s.rSecret, x.s.revoked = x.r, true
	}
	if from < 0 {
		return nil // nothing was missing
	}
	if v.wait != nil && wait != nil {
		w.tradeDone(wc.id, *wait) // the trade the file was waiting for did happen
	}
	w.swapMissed(wc.id, states[from].UserSats)
	if len(gens) > len(v.gens) {
		v.exitSent = false
		if v.spliceTx, v.spliceFinished = splice, splice == nil; len(v.gens) > 0 {
			v.log("The exchange added buying capacity")
		}
	}
	v.gens, v.states, v.splices = gens, states, nil
	v.wait, v.waitWhy, v.next, v.offered, v.towerOffer = nil, "", nil, false, false
	last := v.latest()
	v.behind, v.taken = true, last.Index+1
	for _, s := range states[from:] {
		v.log("State #%d: %s", s.Index, s.Label)
		if s != last && s.Gen == last.Gen && !s.revoked {
			v.exchFault = fmt.Sprintf("the exchange didn't hand over its secret for state #%d", s.Index)
		}
	}
	return nil
}

// swapMissed: the wallet's file has a swap whose selling side on this coin
// isn't signed, but the vault has moved on: user is the user's share right
// after the file's newest state there.
func (w *Wallet) swapMissed(chain string, user int64) {
	s := w.swap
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
	w.swap = nil
}

// swapStill: the file has a swap whose selling side on this coin isn't signed
// yet, and the exchange still holds its offer for it (same). If it doesn't,
// the swap was given up after this copy was made: signing that side now would
// leave the vault waiting for an answer that never comes.
func (w *Wallet) swapStill(chain string, same func(s *wSwap) bool) bool {
	s := w.swap
	if s == nil {
		return false
	}
	if last, _, _ := s.second(); last != chain {
		return false
	}
	if same(s) {
		return true
	}
	w.swap = nil
	w.halfHist(s)
	w.notify(chain, "Only half of a swap happened: "+w.halfText(s))
	return false
}

// tookOver tells the user what catching up found, and ends what the file was
// in the middle of.
func (w *Wallet) tookOver(chain string, l looks, stuck bool) {
	if l.behind {
		msg := "This copy of your wallet was from before your last trades here. It has caught up with the exchange, but its History doesn't have those trades."
		if stuck {
			msg = "This copy of your wallet was from before your last trades here. " + settleOnly
		}
		w.notify(chain, msg)
		if b := w.buys[chain]; b != nil && b.End == "" { // it may have been finished since
			w.buyEnd(chain, fmt.Sprintf("Buying %s in one step stopped: this copy of your wallet was from before your last trades. Look at what's in your vault before you buy again", fmtCoin(b.Sats, w.tickerOf(chain))), false)
		}
	}
	w.ordersMissed(chain)
}

// ordersMissed cancels limit orders the wallet's file doesn't know: it was
// from before they were placed, and the wallet signs a fill only for an order
// it knows. (Nobody but the user can say whether an order is really theirs.)
func (w *Wallet) ordersMissed(chain string) {
	var b BookResp
	if len(w.asked) > 0 || w.call("/v1/book", BookReq{chain, w.Account}, &b) != nil {
		return // signFills does the same when one of them fills
	}
	n := 0
	for _, m := range b.Mine {
		if w.orders[m.ID] == nil && (m.Status == "open" || m.Status == "waiting") && w.call("/v1/book/cancel", CancelReq{w.Account, m.ID, true}, nil) == nil {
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
func (w *Wallet) letGo(wc *wChain, v *wVault) error {
	if v.offer == nil || v.closed != "" {
		return nil
	}
	l, has := v.latest(), false // whether the watchtower has the offered state
	if w.tower != "" {
		if err := w.towerSend(true); err != nil && !w.towerAsked {
			return userErr("Your last trade here was interrupted, and your wallet needs your watchtower's answer before it goes on. Try again in a moment. (%v)", err)
		}
		for _, n := range w.towerKnew {
			if n.Exit != v.gen().exitTx.TxHash().String() || n.Index <= l.Index {
				continue
			}
			if n.Agreed > l.Index+1 || n.Agreed == 0 && n.State != l.utx.TxHash().String() {
				v.blocked = true
			}
			has = true
		}
	}
	s := v.next
	if !v.blocked && !secretMatches(s, v.offer) {
		s = findSecret(v.key, l.Index+1, v.offer)
	}
	v.offer = nil
	if v.blocked = v.blocked || s == nil; v.blocked {
		w.notify(wc.id, "This copy of your wallet was from before your last trade here, which was interrupted. "+settleOnly)
		return nil
	}
	v.next, v.offered, v.towerOffer = s, true, has
	return w.dropUTXO(wc.id, v) // (or the next request does it)
}

// settleOnly: the wallet has no secret for the newest state, so it can't
// give it up for a next one.
const settleOnly = "It can't trade in this vault any more: press Settle to get your share back, then lock your coins again."

// stuck: see settleOnly.
func (v *wVault) stuck() bool {
	return len(v.states) > 0 && v.closed == "" && (v.latest().uSecret == nil || v.blocked)
}

// sureOf is catchUp with a message for the user, and a pause between tries
// while the exchange doesn't answer (unless now is set).
func (w *Wallet) sureOf(wc *wChain, v *wVault, now bool) error {
	if v.sure || v.closed != "" || len(v.states) == 0 {
		return w.letGo(wc, v)
	}
	if !now && time.Since(v.looked) < lookAgain {
		return v.lookErr
	}
	err := w.catchUp(wc, v)
	v.looked, v.lookErr = time.Now(), err
	if err == nil {
		w.tookOver(wc.id, v.looks, v.stuck())
		err = w.letGo(wc, v)
	}
	return err
}

// towerMarks are what the wallet puts on a state it gives its watchtower, made
// with the vault's key. When the watchtower says what it has, the wallet looks
// for them (ownWords): otherwise anyone running a watchtower could keep it from
// publishing its newest state by speaking of a newer one.
func (v *wVault) towerMarks(exit string, index int, state string, agreed int) (m [2][]byte) {
	for i, s := range []string{fmt.Sprintf("newest %s %d %s", exit, index, state), fmt.Sprintf("agreed %s %d", exit, agreed)} {
		h := hmac.New(sha256.New, v.key.Serialize())
		h.Write([]byte("castlekeep-tower-mark " + s))
		m[i] = h.Sum(nil)[:16]
	}
	return m
}

// ownWords are the watchtower's answers that carry this wallet's own marks.
func (w *Wallet) ownWords(all []TowerNewest) (out []TowerNewest) {
	for _, n := range all {
		for _, wc := range w.chains {
			for _, v := range wc.vaults() {
				for _, g := range v.gens {
					if g.exitTx.TxHash().String() != n.Exit {
						continue
					}
					m := v.towerMarks(n.Exit, n.Index, n.State, n.Agreed)
					if hmac.Equal(m[0], n.Marks[0]) && hmac.Equal(m[1], n.Marks[1]) {
						out = append(out, n)
					}
				}
			}
		}
	}
	return out
}

// mayPublish: is this state of ours certainly the newest? (After an exit
// request, before the wallet publishes it.)
func (w *Wallet) mayPublish(wc *wChain, v *wVault, g *vgen, l *pstate) bool {
	if l.exchSigU == nil {
		return false // see settleOnly: the exchange or the watchtower publishes it
	}
	taken := v.taken == l.Index+1
	for _, n := range w.towerKnew {
		if n.Exit != g.exitTx.TxHash().String() {
			continue
		}
		if n.State != l.utx.TxHash().String() && n.Index >= l.Index && v.maybeOff() {
			// The watchtower had this state before the file did (towerBefore). So
			// it was called off since, and our secret for it is given up.
			v.hold("Your watchtower has another state in place of the last one in this copy of your wallet, so your wallet leaves publishing to it")
			return false
		}
		if n.State == l.utx.TxHash().String() || n.Index < l.Index && !taken || n.Index == l.Index && n.State == "" {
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
	if v.sure && !taken {
		return true
	}
	if wc.c.confs(g.exitTx) >= max(1, v.def.delay/2) {
		return true
	}
	if taken {
		v.hold("Your wallet took state #%d over from the exchange after it was opened from an older copy. It gives the exchange up to %d blocks to publish that state before it does so itself", l.Index, v.def.delay/2)
		return false
	}
	v.hold("This copy of your wallet could be older than your last trade, and the exchange doesn't answer. Publishing an old state would cost you the vault, so your wallet waits up to %d blocks for the exchange before it publishes state #%d", v.def.delay/2, l.Index)
	return false
}

// unsure: a Bitcoin or Litecoin vault here may have a newer state than the
// file, so what the watchtower has matters.
func (w *Wallet) unsure() bool {
	for _, wc := range w.chains {
		for _, v := range wc.vaults() {
			if (!v.sure || v.offer != nil) && v.closed == "" {
				return true
			}
		}
	}
	return false
}

// hold logs why nothing is published, once.
func (v *wVault) hold(f string, a ...any) {
	if msg := fmt.Sprintf(f, a...); msg != v.held {
		v.held = msg
		v.log("%s", msg)
	}
}

// findVaults looks for open vaults at the exchange that this wallet's file
// doesn't have. (w.mu held.)
func (w *Wallet) findVaults(wc *wChain) error {
	if !wc.seeking || wc.vault != nil && wc.vault.closed == "" {
		return nil
	}
	if time.Since(wc.soughtAt) < lookAgain {
		return wc.seekErr
	}
	wc.seekErr = w.findVault(wc)
	wc.soughtAt, wc.seeking = time.Now(), wc.seekErr != nil
	return wc.seekErr
}

func (w *Wallet) findVault(wc *wChain) error {
	var all LookResp
	if err := w.call("/v1/vault/look", LookReq{Account: w.Account, Chain: wc.id, Have: -1}, &all); tooOld(err) {
		return nil
	} else if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, v := range wc.vaults() {
		known[v.id] = true
	}
	var found []*wVault
	for _, id := range all.Vaults {
		if known[id] {
			continue
		}
		var r LookResp
		if err := w.call("/v1/vault/look", LookReq{Account: w.Account, Chain: wc.id, VaultID: id, Have: -1}, &r); err != nil {
			return err
		}
		v, err := w.vaultFrom(wc, id, r)
		if isLater(err) {
			return err
		}
		if err != nil {
			fmt.Printf("The exchange has a vault of yours on %s (%s) that this wallet can't open: %v\n", wc.cfg.Info.Name, id, err)
			continue
		}
		found = append(found, v)
	}
	if len(found) == 0 {
		return nil
	}
	// There can be one that's being left and a newer one: that one last.
	left := map[*wVault]bool{}
	for _, v := range found {
		left[v] = wc.c.isSeen(v.gen().exitTx)
	}
	sort.SliceStable(found, func(i, j int) bool { return left[found[i]] && !left[found[j]] })
	for _, v := range found {
		if wc.vault != nil && !wc.vault.over() {
			wc.old = append(wc.old, wc.vault)
		}
		wc.vault = v
		if left[v] {
			w.watch(wc, v) // it may be closed already, with the user's share still to come
		}
		if v.closed == "" && w.settledSince(wc, v) {
			w.notify(wc.id, fmt.Sprintf("This copy of your wallet was from before you opened a vault here that you have settled since. Your share of it, %s, is in your wallet.", fmtCoin(v.latest().UserSats, wc.cfg.Info.Ticker)))
		} else if s := v.published; s != nil && v.publishedBy == "user" && s.uIdx >= 0 {
			w.notify(wc.id, fmt.Sprintf("This copy of your wallet was from before you opened a vault here that you have left since. It collects your share of it by itself: %s.", fmtCoin(s.uAmt, wc.cfg.Info.Ticker)))
		} else {
			w.notify(wc.id, foundAgain(v.latest().UserSats, wc.cfg.Info.Ticker))
		}
	}
	w.ordersMissed(wc.id)
	return w.saveNow()
}

func foundAgain(sats int64, ticker string) string {
	return fmt.Sprintf("This copy of your wallet was from before you opened your vault here. It has found it again: %s of it is yours.", fmtCoin(sats, ticker))
}

// vaultFrom rebuilds a vault from the exchange's record of it, if its keys
// and addresses are the wallet's.
func (w *Wallet) vaultFrom(wc *wChain, id string, r LookResp) (*wVault, error) {
	if r.Def == nil {
		return nil, errors.New("its keys are missing")
	}
	def, _, _, err := vaultRec{Def: *r.Def}.load()
	if err != nil {
		return nil, err
	}
	n, ok := wc.hd.numberOf(def.userPay)
	if !ok {
		return nil, errors.New("it doesn't pay to this wallet")
	}
	k := wc.hd.vaultKey(n)
	if def.hidden {
		c, err := privateChain(k)
		if err != nil || !bytes.Equal(c.public(), def.ucRaw) {
			return nil, errors.New("its key isn't this wallet's")
		}
	} else if !bytes.Equal(xonly(k), def.user) {
		return nil, errors.New("its key isn't this wallet's")
	}
	for _, s := range [][]byte{def.userAnchor, def.userSweep} {
		if i, ok := wc.hd.numberOf(s); !ok {
			return nil, errors.New("it doesn't pay to this wallet")
		} else if i > n {
			n = i
		}
	}
	if def.delay != wc.cfg.ExitDelay || def.d2 != wc.cfg.PenaltyDelay || !payable(def.exchPay) {
		return nil, errors.New("its rules aren't the usual ones")
	}
	v := &wVault{looks: looks{sure: true}, id: id, key: k, def: def}
	if err := w.takeOver(wc, v, r); err != nil {
		return nil, err
	}
	v.offer = r.Offer
	wc.hd.skipTo(n)
	return v, nil
}

// ------------------------------------------------------------------ EVM chains

// ethCatchUp is catchUp for an EVM vault. An old state is only out of date
// there, never punished, but nothing new can be agreed after it.
func (w *Wallet) ethCatchUp(we *wEth, v *wEthVault) error {
	if v.sure || v.closed != "" {
		return nil
	}
	have := len(v.states) - 1
	if have < 0 && !v.mined {
		return nil // its number is still a guess (ethRegister)
	}
	var r LookResp
	err := w.call("/v1/vault/look", LookReq{Account: w.Account, Chain: we.id, VaultID: v.key(), Have: have}, &r)
	if refused(err) && have < 0 && strings.Contains(err.Error(), unknownVault) || tooOld(err) {
		v.sure = true // not registered yet: ethRegister does that
		return nil
	} else if err != nil {
		return err
	}
	if err := w.ethTakeOver(we, v, r); err != nil {
		return err
	}
	v.expect(r.Fund)
	v.sure = true
	if v.wait == nil && !w.swapStill(we.id, func(s *wSwap) bool {
		_, off, _ := s.second()
		return off.Eth != nil && bytes.Equal(r.Offer, offerMark(off.Eth.Nonce, off.Eth.UserSats))
	}) && len(r.Offer) > 0 {
		v.offered, v.copied = true, true
		w.dropNow(we.id)
	}
	return w.saveNow()
}

func (w *Wallet) ethTakeOver(we *wEth, v *wEthVault, r LookResp) error {
	have := len(v.states) - 1
	if r.Index <= have {
		return nil
	}
	bad := func(what string) error {
		return userErr("The exchange's record of your vault doesn't check out: %s.", what)
	}
	states := append([]*ethState(nil), v.states...)
	for _, s := range ethStatesLoad(r.EVM) {
		if s.Index < len(states) {
			continue
		}
		if s.Index != len(states) {
			return bad("a state is missing")
		}
		states = append(states, s)
	}
	l := states[max(0, len(states)-1)]
	if l.Index != r.Index {
		return bad("its newest state is missing")
	}
	cv, err := we.cv(v).readVaultID(v.id)
	if err != nil {
		return laterErr{userErr("Your wallet couldn't read the %s. Try again in a moment.", contractWord(we.id))}
	}
	if l.UserSats < 0 || l.ExchSats < 0 || l.UserSats+l.ExchSats > cv.amount && !cv.closed {
		return bad("its newest state doesn't fit the vault")
	}
	if !we.mySigOK(v, l) || !we.exchSigOK(v, "castlekeep-state", l.Index, l.UserSats, l.exchSig) {
		return bad(fmt.Sprintf("state #%d isn't signed by both of you", l.Index))
	}
	v.unproven = v.unproven || len(states) > have+2 // only the newest one is checked
	missed := len(states) - have - 1
	if p := v.wait; p != nil && p.Off.Nonce < len(states) && states[p.Off.Nonce].UserSats == p.Off.UserSats {
		w.tradeDone(we.id, p.Note) // only the exchange's answer was missing
		missed--
	}
	if missed > 0 {
		v.behind = true
		w.swapMissed(we.id, states[have+1].UserSats)
	}
	v.wait, v.states, v.offered, v.openWhy = nil, states, false, ""
	for _, s := range states[have+1:] {
		v.log("State #%d: %s", s.Index, s.Label)
	}
	return nil
}

// mySigOK: the wallet did sign this state itself.
func (we *wEth) mySigOK(v *wEthVault, s *ethState) bool {
	if v.pq == nil {
		return we.cv(v).signedBy(we.addr, "castlekeep-state", v.id, int64(s.Index), s.UserSats, s.userSig)
	}
	return pqVerify(v.pq.book.Key(), we.cv(v).message("castlekeep-state", v.id, int64(s.Index), s.UserSats), s.userSig)
}

// ethSureOf is sureOf for an EVM vault.
func (w *Wallet) ethSureOf(we *wEth, v *wEthVault, now bool) error {
	if v.sure || v.closed != "" {
		return nil
	}
	if !now && time.Since(v.looked) < lookAgain {
		return v.lookErr
	}
	err := w.ethCatchUp(we, v)
	v.looked, v.lookErr = time.Now(), err
	if err == nil && len(v.states) > 0 {
		w.tookOver(we.id, v.looks, false)
	}
	return err
}

// ethFind looks for an open vault at the exchange that this wallet's file
// doesn't have, and checks it on the contract. (w.mu held.)
func (w *Wallet) ethFind(we *wEth) error {
	if !we.seeking || we.vault != nil && we.vault.closed == "" {
		return nil
	}
	if (we.c.contract == "" || we.c.public && !we.checked) && !we.olderReady(false) {
		return nil // not ready to look yet
	}
	if time.Since(we.soughtAt) < lookAgain {
		return we.seekErr
	}
	we.seekErr = w.ethFindVault(we)
	we.soughtAt, we.seeking = time.Now(), we.seekErr != nil
	return we.seekErr
}

// olderReady: the contract before this one is known, and it's the real one.
func (we *wEth) olderReady(pq bool) bool {
	o := we.c.older
	if pq {
		o = we.q.older
	}
	return o != nil && o.contract != "" && (!we.c.public || o.codeOK(o.contract))
}

func (w *Wallet) ethFindVault(we *wEth) error {
	// A payment from this address that waits for a block can be a deposit
	// that nobody can see yet.
	if n, err := we.c.inLine(we.addr); err != nil || n > 0 {
		return laterErr{userErr("Your wallet is still looking for your vaults: a payment of yours is waiting for a block. Try again in a moment.")}
	}
	var all LookResp
	for i := 0; i < 8; i++ { // (the exchange looks at some of the contract's vaults each time)
		all = LookResp{}
		if err := w.call("/v1/vault/look", LookReq{Account: w.Account, Chain: we.id, Have: -1, Owner: we.addr}, &all); tooOld(err) {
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
		var info EthInfoResp
		if err := w.call("/v1/eth/info", EthChainReq{we.id}, &info); err != nil {
			return err
		}
		if !we.c.addrOK(info.ExchAddr) {
			return userErr("The exchange's address on %s doesn't look right.", evmName(we.id))
		}
		we.exchAddr = info.ExchAddr
	}
	for i, key := range append(all.Vaults, all.New...) {
		pq, id, ok := parseEthVault(we.id, key)
		if !ok || we.vault != nil && we.vault.key() == key {
			continue
		}
		ready := we.c.contract != "" && (!we.c.public || we.checked)
		if onOldContract(id) && we.c.older != nil {
			ready = we.olderReady(pq)
		} else if pq {
			ready = we.pqReady()
		}
		if !ready {
			return laterErr{userErr("Your wallet is still looking for your vaults. Try again in a moment.")}
		}
		r := LookResp{Index: -1}
		if i < len(all.Vaults) {
			if err := w.call("/v1/vault/look", LookReq{Account: w.Account, Chain: we.id, VaultID: key, Have: -1}, &r); err != nil {
				return err
			}
		}
		v, sats, err := w.ethVaultFrom(we, pq, id, r)
		if isLater(err) {
			return err
		}
		if err != nil {
			fmt.Printf("The exchange has a vault of yours on %s (#%s) that this wallet can't open: %v\n", evmName(we.id), vaultName(id), err)
			continue
		}
		we.vault = v
		w.ordersMissed(we.id)
		w.notify(we.id, foundAgain(sats, we.ticker))
		return w.saveNow()
	}
	if all.More {
		return laterErr{userErr("Your wallet is still looking for your vaults. Try again in a moment.")}
	}
	return nil
}

// ethVaultFrom also says how much of the vault is the user's.
func (w *Wallet) ethVaultFrom(we *wEth, pq bool, id *big.Int, r LookResp) (*wEthVault, int64, error) {
	v := &wEthVault{looks: looks{sure: true}, id: id, userLast: -1, openTx: "found", mined: true}
	c := we.c.at(id)
	if pq {
		c = we.q.at(id)
	}
	cv, err := c.readVaultID(id)
	switch {
	case err != nil:
		return nil, 0, laterErr{userErr("Your wallet couldn't read the %s. Try again in a moment.", contractWord(we.id))}
	case cv.closed || !we.ours(cv):
		return nil, 0, errors.New("it isn't this wallet's, or it has closed")
	}
	if pq {
		uk, ek, err := c.readKeys(id)
		if err != nil {
			return nil, 0, laterErr{userErr("Your wallet couldn't read the %s. Try again in a moment.", contractWord(we.id))}
		}
		v.pq = &pqSide{theirKey: ek, theirMax: -1}
		if len(r.Exch) == 0 || bytes.Equal(ek, r.Exch) {
			v.pq.book = w.findBook(we, c.contract, id, uk, ek)
		}
		if v.pq.book == nil {
			return nil, 0, errors.New("its one-time keys aren't this wallet's")
		}
	}
	if err := w.ethTakeOver(we, v, r); err != nil || len(v.states) == 0 {
		return v, cv.userDep, err // (not registered yet: ethRegister does that)
	}
	v.expect(r.Fund)
	return v, v.latest().UserSats, nil
}

// expect: the exchange has sent buying capacity which this copy never asked
// for (or it asked for another amount, which came to nothing). The next state
// adds it once it's on the chain, if the exchange can show that the wallet did
// ask (ethCapacityAgree).
func (v *wEthVault) expect(fund int64) {
	if fund > 0 && (!v.capPending || v.capSats != fund) && v.exchFault == "" {
		v.capPending, v.capUnsure, v.capSats, v.capFor = true, false, fund, -1
	}
}

// moreCoins: after catching up, the vault on the chain can hold buying
// capacity that isn't in a state yet, which this copy never asked for.
func (v *wEthVault) moreCoins(onChain int64) {
	if v.behind && !v.capPending && v.exchFault == "" && v.wait == nil && len(v.states) > 0 && onChain > v.lockedNow() {
		v.capPending, v.capUnsure, v.capSats, v.capFor = true, false, onChain-v.lockedNow(), -1
	}
}

// ------------------------------------------------------------------ the server's copy

// saveSafe saves the wallet's file and, for a wallet with an account or a
// backup on the server, brings that copy up to date as well: the next step
// can't be undone, and a wallet opened from an older copy would not know of
// it. An error means it may not go on. (w.mu held.)
func (w *Wallet) saveSafe() error {
	if err := w.saveNow(); err != nil {
		return err
	}
	f := w.first()
	b := f.backup
	if b == nil || f.lastSaved == nil || b.paused && strings.Contains(b.err, "no backup under") {
		return nil
	}
	switch {
	case b.paused && b.err == "":
		return userErr("This wallet is signing out.")
	case b.paused:
		return userErr("Your wallet is in use somewhere else, so this copy has stopped: %s", b.err)
	}
	b.line.Lock()
	defer b.line.Unlock()
	if bytes.Equal(b.sent, f.lastSaved) {
		return nil
	}
	b.turn++ // what the sender in the background has is older now: it drops it
	data := f.lastSaved
	if err := askTwice(func() error { return b.put(data, false) }); err != nil {
		if b.failed(err); !b.paused {
			b.data = data
			f.backupKick()
		}
		return userErr("The copy of your wallet on the server couldn't be brought up to date, so nothing was handed over. Try again in a moment. (%v)", err)
	}
	b.last, b.err, b.sent, b.data = time.Now(), "", data, nil
	return nil
}
