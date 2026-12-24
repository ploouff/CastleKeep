package main

// The quantum-resistant vault (contract/CastleVaultPQ.sol) in the separate
// exchange and wallet programs. Messages and steps are the ones in
// vault_eth.go; what changes is how each side signs and checks:
//
//   - each side has a book of 1,024 one-time keys per vault (vault_eth_quantum_keys.go). The
//     contract records both books' keys when the vault opens, so before
//     locking, the wallet asks the exchange for a fresh book's key
//     (/v1/eth/pq/book). The exchange only registers a vault that records
//     one of its own books made for that account.
//   - every signature uses the next unused page, which is recorded as used
//     in the saved file before the signature leaves the program; a page is
//     never used for a second message, even if a trade is abandoned.
//   - the exit request is signed too, always with the book's last page: it is
//     the same message every time, so signing it again gives the same
//     signature and needs nothing from the exchange.
//   - after loading its file (a restart, or a restored backup that may be
//     behind) the wallet asks the exchange for the highest page of its own
//     it has seen (/v1/eth/pq/pages) and carries on after it.
//
// Limits: only the coins inside the vault are protected this way. The
// wallet's address, gas and payouts stay ordinary ECDSA. Test networks only.
// Not audited.

import (
	"bytes"
	"fmt"
	"math/big"
	"strings"
	"sync"
)

const (
	pqExitPage = pqPages - 1 // kept for the exit request
	pqMaxBooks = 3           // books the exchange keeps per account for vaults not opened yet
)

// pqSide is one side's part of a quantum-resistant vault.
type pqSide struct {
	book     *pqBook // this side's one-time keys
	theirKey []byte  // the other side's book key, as the contract records it
	theirMax int     // the highest page of theirs seen so far (-1: none)
	synced   bool    // wallet: pages checked with the exchange since loading
}

type EthBookReq struct{ Account, Chain string }
type EthBookResp struct {
	Key      []byte // the new book's key, for open()
	Contract string // the exchange's CastleVaultPQ
}
type EthPagesReq struct{ Account, Chain, VaultID string }
type EthPagesResp struct{ UserMax int } // -1: none seen

// ethVaultKey is how both programs name an EVM vault in messages: its number
// on CastleVault, or "q" and its number on CastleVaultPQ.
func ethVaultKey(pq bool, id *big.Int) string {
	if pq {
		return "q" + id.String()
	}
	return id.String()
}

func parseEthVault(chain, s string) (pq bool, id *big.Int, ok bool) {
	pq = chain != solID && strings.HasPrefix(s, "q")
	if pq {
		s = s[1:]
	}
	id, ok = vaultNumber(chain, s)
	return pq, id, ok
}

// vaultNumber reads a vault's number on a contract, as both programs write it:
// plain digits, and no more than the contract can have (on Solana: an address
// and a slot, chain_sol_engine.go).
func vaultNumber(chain, s string) (id *big.Int, ok bool) {
	bits := 256
	if chain == solID {
		bits = 320
	}
	if len(s) > 97 {
		return nil, false
	}
	id, ok = new(big.Int).SetString(s, 10)
	if !ok || id.Sign() < 0 || id.BitLen() > bits || id.String() != s {
		return nil, false
	}
	return id, true
}

// pqPagesText is what the page shows about a book.
func pqPagesText(b *pqBook) string {
	return fmt.Sprintf("%d of %d one-time keys used", b.next, pqExitPage)
}

// ------------------------------------------------------------------ exchange side

// cv is the contract a vault lives on.
func (xe *xEth) cv(v *xEthVault) *EthEngine {
	if v.pq != nil {
		return xe.q.at(v.id)
	}
	return xe.c.at(v.id)
}

func (x *Exchange) saveNow() error {
	x.save()
	if x.file != "" && x.saveErr != "" {
		return userErr("The exchange couldn't save its file, so it signed nothing.")
	}
	return nil
}

var bookMaker sync.Mutex

// ethBook makes a fresh book of one-time keys for a vault the account is
// about to open, and gives its key.
func (x *Exchange) ethBook(r EthBookReq) (EthBookResp, error) {
	x.mu.Lock()
	xe, err := x.evmc(r.Chain)
	if err == nil && xe.q.contract == "" {
		err = userErr("The exchange has no quantum-resistant contract on %s yet.", evmName(xe.id))
	}
	if err == nil && xe.mode == "offline" {
		err = userErr("The exchange is offline.")
	}
	if err == nil && x.guard != nil && !x.guard.books.allow(r.Account) {
		err = limitErr("Too many new quantum-resistant vaults from your wallet. Wait a minute and try again.")
	}
	x.mu.Unlock()
	if err != nil {
		return EthBookResp{}, err
	}
	b := newPQBook()
	bookMaker.Lock() // one at a time, so they never take more than one of the computer's processors
	key := b.Key()   // about a million hashes: done without holding x.mu
	bookMaker.Unlock()
	x.mu.Lock()
	defer x.mu.Unlock()
	if xe.pqPending == nil {
		xe.pqPending = map[string][]*pqBook{}
	}
	books := append(xe.pqPending[r.Account], b)
	if len(books) > pqMaxBooks {
		books = books[len(books)-pqMaxBooks:]
	}
	xe.pqPending[r.Account] = books
	if err := x.saveNow(); err != nil {
		return EthBookResp{}, err
	}
	return EthBookResp{key, xe.q.contract}, nil
}

// pqTake finds the account's waiting book with this key and hands it over.
func (xe *xEth) pqTake(account string, key []byte) *pqBook {
	books := xe.pqPending[account]
	for i, b := range books {
		if bytes.Equal(b.Key(), key) {
			xe.pqPending[account] = append(books[:i:i], books[i+1:]...)
			return b
		}
	}
	return nil
}

func (x *Exchange) ethPages(r EthPagesReq) (EthPagesResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	_, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return EthPagesResp{}, err
	}
	if v.pq == nil || v.account != r.Account {
		return EthPagesResp{}, userErr("That isn't one of your quantum-resistant vaults.")
	}
	return EthPagesResp{v.pq.theirMax}, nil
}

// ethSign signs a state or settle message (tag) for vault v. On a
// quantum-resistant vault the page is saved as used before signing.
func (x *Exchange) ethSign(xe *xEth, v *xEthVault, tag string, nonce int, user int64) ([]byte, error) {
	if v.pq == nil {
		return xe.cv(v).signFor(xe.key, tag, v.id, int64(nonce), user)
	}
	b := v.pq.book
	if b.next >= pqExitPage {
		return nil, userErr("The exchange has used all its one-time keys for this vault. Settle it or request an exit, then open a new one.")
	}
	page := b.next
	b.next++
	if err := x.saveNow(); err != nil {
		return nil, err
	}
	return b.signPage(page, xe.cv(v).message(tag, v.id, int64(nonce), user)), nil
}

// userSigOK checks the wallet's signature on a state or settle message.
func (xe *xEth) userSigOK(v *xEthVault, tag string, nonce int, user int64, sig []byte) bool {
	if v.pq == nil {
		return xe.cv(v).signedBy(v.user, tag, v.id, int64(nonce), user, sig)
	}
	page := pqPage(sig)
	if page <= v.pq.theirMax || page >= pqExitPage || !pqVerify(v.pq.theirKey, xe.cv(v).message(tag, v.id, int64(nonce), user), sig) {
		return false // a used page, the exit page, or not a good signature
	}
	v.pq.theirMax = page
	return true
}

// ethSubmit is the calldata to submit a state during an exit.
func ethSubmit(pq bool, id *big.Int, st *ethState) string {
	if pq {
		return pqSubmitCall(id, int64(st.Index), st.UserSats, st.userSig, st.exchSig)
	}
	return submitData(id, int64(st.Index), st.UserSats, st.userSig, st.exchSig)
}

// ------------------------------------------------------------------ wallet side

func (we *wEth) cv(v *wEthVault) *EthEngine {
	if v.pq != nil {
		return we.q.at(v.id)
	}
	return we.c.at(v.id)
}

// key is the vault's name in messages to the exchange.
func (v *wEthVault) key() string { return ethVaultKey(v.pq != nil, v.id) }

// pqReady says whether this wallet can open a quantum-resistant vault here.
func (we *wEth) pqReady() bool {
	return we.q.contract != "" && (!we.c.public || we.qChecked)
}

func (w *Wallet) saveNow() error {
	w.save()
	if f := w.first(); f.file != "" && f.saveErr != "" {
		return userErr("Couldn't save your wallet file, so nothing was signed: %s", f.saveErr)
	}
	return nil
}

// pqSync: after loading, ask the exchange for the highest page of ours it
// has seen, and carry on after it (and after any in our own states).
func (w *Wallet) pqSync(we *wEth, v *wEthVault) error {
	if v.pq.synced {
		return nil
	}
	var r EthPagesResp
	if err := w.call("/v1/eth/pq/pages", EthPagesReq{w.Account, we.id, v.key()}, &r); err != nil {
		return userErr("Couldn't ask the exchange which of your one-time keys it has seen, so nothing was signed: %v", err)
	}
	next := r.UserMax + 1
	for _, s := range v.states {
		if p := pqPage(s.userSig); p >= next && p < pqExitPage {
			next = p + 1
		}
	}
	if b := v.pq.book; next > b.next {
		v.log("Skipped one-time keys %d to %d: the exchange has seen them (this file was behind)", b.next, next-1)
		b.next = next
	}
	v.pq.synced = true
	return w.saveNow()
}

// ethSign signs a state or settle message (tag) for our vault. On a
// quantum-resistant vault the page is saved as used before signing.
func (w *Wallet) ethSign(we *wEth, v *wEthVault, tag string, nonce int, user int64) ([]byte, error) {
	if v.pq == nil {
		return we.cv(v).signFor(we.key, tag, v.id, int64(nonce), user)
	}
	if err := w.pqSync(we, v); err != nil {
		return nil, err
	}
	b := v.pq.book
	if b.next >= pqExitPage {
		return nil, userErr("All of this vault's one-time keys are used. Request an exit to get your coins out.")
	}
	page := b.next
	b.next++
	if err := w.saveNow(); err != nil {
		return nil, err
	}
	return b.signPage(page, we.cv(v).message(tag, v.id, int64(nonce), user)), nil
}

// exchSigOK checks the exchange's signature on a state or settle message.
func (we *wEth) exchSigOK(v *wEthVault, tag string, nonce int, user int64, sig []byte) bool {
	if v.pq == nil {
		return we.cv(v).signedBy(we.exchAddr, tag, v.id, int64(nonce), user, sig)
	}
	page := pqPage(sig)
	if page < 0 || page >= pqExitPage || !pqVerify(v.pq.theirKey, we.cv(v).message(tag, v.id, int64(nonce), user), sig) {
		return false
	}
	if page > v.pq.theirMax {
		v.pq.theirMax = page
	}
	return true
}

// pqExit is the calldata for our exit request: the exit message signed with
// the book's last page.
func (we *wEth) pqExit(v *wEthVault) string {
	return pqExitCall(v.id, false, v.pq.book.signPage(pqExitPage, we.cv(v).exitMessage(v.id)))
}

// pqFind looks for our vault on the contract by its keys, when the open
// transaction's hash wasn't saved (the program stopped while sending it).
func (we *wEth) pqFind(v *wEthVault) *big.Int {
	b, err := we.cv(v).ethCall(calldata("nextId()"))
	if err != nil || len(b) < 32 {
		return nil
	}
	mine, end := v.pq.book.Key(), new(big.Int).SetBytes(b[:32])
	for i := int64(0); i < 64; i++ {
		id := new(big.Int).Add(v.id, big.NewInt(i))
		if id.Cmp(end) >= 0 {
			break
		}
		if uk, ek, err := we.q.at(id).readKeys(id); err == nil && bytes.Equal(uk, mine) && bytes.Equal(ek, v.pq.theirKey) {
			return id
		}
	}
	return nil
}
