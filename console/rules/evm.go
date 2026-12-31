package rules

// The rules for vaults in a contract (rules/rules.go): Ethereum and the networks like
// it, and Solana. The contract itself checks the signatures too (contract/,
// solana/): what's decided here is whether a side signs, and whether it goes on
// after what the other side signed.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	secpecdsa "github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// signedBy: sig is the ordinary signature of the side with address addr on such
// a message, for vault id in the contract c speaks for.
func signedBy(e *nodes.EthEngine, addr, tag string, id *big.Int, nonce, user int64, sig []byte) bool {
	if e.Sol == nil {
		return strings.EqualFold(recoverAddr(e.Digest(tag, id, nonce, user), sig), addr)
	}
	return solSigned(addr, e.SolSaid(tag, id, nonce, user), sig)
}

func solSigned(addr string, msg, sig []byte) bool {
	a, err := nodes.ParseSolAddr(addr)
	return err == nil && msg != nil && len(sig) == ed25519.SignatureSize && ed25519.Verify(a[:], msg, sig)
}

// recoverAddr returns the Ethereum address that made sig (r||s||v) over digest.
func recoverAddr(digest, sig []byte) string {
	if len(sig) != 65 {
		return ""
	}
	c := append([]byte{sig[64]}, sig[:64]...)
	pk, _, err := secpecdsa.RecoverCompact(c, digest)
	if err != nil {
		return ""
	}
	return "0x" + hex.EncodeToString(nodes.Keccak(pk.SerializeUncompressed()[1:])[12:])
}

// ClaimedBy: the owner of a vault (its address at the contract) says it belongs
// to this account at the exchange.
func ClaimedBy(e *nodes.EthEngine, addr string, id *big.Int, account string, sig []byte) bool {
	d := nodes.ClaimDigest(e.ChainID, e.Contract, id.String(), account)
	if e.Sol != nil {
		return solSigned(addr, append([]byte("castlekeep-claim"), d...), sig)
	}
	return strings.EqualFold(recoverAddr(d, sig), addr)
}

// EthSigns is one vault in a contract, as far as signatures go, seen from one
// of its two sides.
type EthSigns struct {
	C            *nodes.EthEngine // the contract it's in
	ID           *big.Int
	Mine, Theirs string  // the two sides' addresses
	PQ           *PQSide // one-time keys (wallet/eth_quantum.go); nil: ordinary signatures
	Once         bool    // a page of theirs only counts if it's newer than all the others
}

// Signed: this is the other side's signature on split s. On a
// quantum-resistant vault its one-time key counts as used from now on.
func (v EthSigns) Signed(what string, s Split, sig []byte) bool {
	if v.PQ == nil {
		return signedBy(v.C, v.Theirs, what, v.ID, int64(s.Index), s.User, sig)
	}
	page := PQPage(sig)
	if page < 0 || page >= PQExitPage || v.Once && page <= v.PQ.TheirMax { // (the last page is for the exit request)
		return false
	}
	if !PQVerify(v.PQ.TheirKey, v.C.Message(what, v.ID, int64(s.Index), s.User), sig) {
		return false
	}
	v.PQ.TheirMax = max(v.PQ.TheirMax, page)
	return true
}

// SignedBoth: a state on record has both sides' signatures.
func (v EthSigns) SignedBoth(s Split, mine, theirs []byte) bool {
	if v.PQ == nil {
		n := int64(s.Index)
		return signedBy(v.C, v.Mine, nodes.ForState, v.ID, n, s.User, mine) && signedBy(v.C, v.Theirs, nodes.ForState, v.ID, n, s.User, theirs)
	}
	msg := v.C.Message(nodes.ForState, v.ID, int64(s.Index), s.User)
	return PQVerify(v.PQ.Book.Key(), msg, mine) && PQVerify(v.PQ.TheirKey, msg, theirs)
}

// Sign signs split s with this side's key k. On a quantum-resistant vault the
// one-time key is saved as used before it signs; spent is what to say when
// there are none left.
func (v EthSigns) Sign(k *btcec.PrivateKey, what string, s Split, save func() error, spent string) ([]byte, error) {
	if v.PQ == nil {
		return v.C.SignFor(k, what, v.ID, int64(s.Index), s.User)
	}
	b := v.PQ.Book
	if b.Next >= PQExitPage {
		return nil, basics.UserErr("%s", spent)
	}
	page := b.Next
	b.Next++
	if err := save(); err != nil {
		return nil, err
	}
	return b.SignPage(page, v.C.Message(what, v.ID, int64(s.Index), s.User)), nil
}

func (s *EthState) Split() Split             { return Split{s.Index, s.UserSats, s.ExchSats} }
func EthOffered(o *talk.EthStateOffer) Split { return Split{o.Nonce, o.UserSats, o.ExchSats} }

// ------------------------------------------------------------------ opening

// OurKind: a vault on the chain is one with this exchange, with the usual
// waiting time, and nobody has started to leave it.
func OurKind(cv nodes.EthChainVault, exch string, delay int64) bool {
	return strings.EqualFold(cv.Exchange, exch) && cv.ExitDelay == delay && !cv.Closed && cv.ExitStart == 0
}

// Between: a vault on the chain is this wallet's, with this exchange (one that
// isn't known yet: any).
func Between(cv nodes.EthChainVault, user, exch string) bool {
	return strings.EqualFold(cv.User, user) && (exch == "" || strings.EqualFold(cv.Exchange, exch))
}

// SameKeys: the contract has the two sides' own books of one-time keys.
func (p *PQSide) SameKeys(mine, theirs []byte) bool {
	return bytes.Equal(mine, p.Book.Key()) && bytes.Equal(theirs, p.TheirKey)
}

// ------------------------------------------------------------------ the other side's record

// NextEthStates adds what a record has after this side's own states (which
// can't be told apart from the record's: only their numbers count).
func NextEthStates(own []*EthState, record []talk.EthStateRec) ([]*EthState, error) {
	out := append([]*EthState(nil), own...)
	for _, s := range EthStatesLoad(record) {
		if s.Index < len(out) {
			continue
		}
		if s.Index != len(out) || s.Split().Short() {
			return nil, errMissing
		}
		out = append(out, s)
	}
	return out, nil
}

// Fits: a state doesn't share out more than the vault holds. (A closed one is
// empty.)
func (s Split) Fits(cv nodes.EthChainVault) error {
	if s.Short() || s.total() > cv.Amount && !cv.Closed {
		return errors.New("its newest state doesn't fit the vault")
	}
	return nil
}

// ------------------------------------------------------------------ during an exit

// Needs: during an exit the user's side should send in the newest state (its
// number, and what the user gets in it) now. least is the least any state so
// far gives the user: with an older one that pays less, the exchange could wait
// and send it in at the last moment, too late to be answered.
func Needs(cv nodes.EthChainVault, index int, user, least int64) bool {
	if cv.HasBest {
		return cv.BestNonce < int64(index)
	}
	return user > cv.UserDep || index > 0 && least < user
}

func LeastFor(states []*EthState) int64 {
	least := states[0].UserSats
	for _, s := range states {
		least = min(least, s.UserSats)
	}
	return least
}

// SubmitCall is the data to send state s in with, during an exit.
func (s *EthState) SubmitCall(c *nodes.EthEngine, id *big.Int, pq bool) string {
	return c.SubmitFor(pq, id, s.Index, s.UserSats, s.UserSig, s.ExchSig)
}

// ------------------------------------------------------------------ buying capacity

// CapDigest is what a wallet signs when it asks for buying capacity: this much
// for this vault (its name at the exchange, and its contract), together with
// its state number index and no other.
func CapDigest(chain, contract, vault string, index int, sats int64) []byte {
	h := sha256.Sum256([]byte(fmt.Sprintf("castlekeep-capacity-v1\n%s\n%s\n%s\n%d\n%d", chain, strings.ToLower(contract), vault, index, sats)))
	return h[:]
}
