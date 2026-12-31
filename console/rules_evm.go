package main

// The rules for vaults in a contract (rules.go): Ethereum and the networks like
// it, and Solana. The contract itself checks the signatures too (contract/,
// solana/): what's decided here is whether a side signs, and whether it goes on
// after what the other side signed.

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/btcsuite/btcd/btcec/v2"
)

// What a signature is for: a state, or settling at once. The contract tells
// them apart, so a trade's signature can never close a vault early.
const (
	forState  = "castlekeep-state"
	forSettle = "castlekeep-settle"
)

// ethSigns is one vault in a contract, as far as signatures go, seen from one
// of its two sides.
type ethSigns struct {
	c            *EthEngine // the contract it's in
	id           *big.Int
	mine, theirs string  // the two sides' addresses
	pq           *pqSide // one-time keys (vault_eth_quantum.go); nil: ordinary signatures
	once         bool    // a page of theirs only counts if it's newer than all the others
}

// signed: this is the other side's signature on split s. On a
// quantum-resistant vault its one-time key counts as used from now on.
func (v ethSigns) signed(what string, s split, sig []byte) bool {
	if v.pq == nil {
		return v.c.signedBy(v.theirs, what, v.id, int64(s.Index), s.User, sig)
	}
	page := pqPage(sig)
	if page < 0 || page >= pqExitPage || v.once && page <= v.pq.theirMax { // (the last page is for the exit request)
		return false
	}
	if !pqVerify(v.pq.theirKey, v.c.message(what, v.id, int64(s.Index), s.User), sig) {
		return false
	}
	v.pq.theirMax = max(v.pq.theirMax, page)
	return true
}

// signedBoth: a state on record has both sides' signatures.
func (v ethSigns) signedBoth(s split, mine, theirs []byte) bool {
	if v.pq == nil {
		n := int64(s.Index)
		return v.c.signedBy(v.mine, forState, v.id, n, s.User, mine) && v.c.signedBy(v.theirs, forState, v.id, n, s.User, theirs)
	}
	msg := v.c.message(forState, v.id, int64(s.Index), s.User)
	return pqVerify(v.pq.book.Key(), msg, mine) && pqVerify(v.pq.theirKey, msg, theirs)
}

// sign signs split s with this side's key k. On a quantum-resistant vault the
// one-time key is saved as used before it signs; spent is what to say when
// there are none left.
func (v ethSigns) sign(k *btcec.PrivateKey, what string, s split, save func() error, spent string) ([]byte, error) {
	if v.pq == nil {
		return v.c.signFor(k, what, v.id, int64(s.Index), s.User)
	}
	b := v.pq.book
	if b.next >= pqExitPage {
		return nil, userErr("%s", spent)
	}
	page := b.next
	b.next++
	if err := save(); err != nil {
		return nil, err
	}
	return b.signPage(page, v.c.message(what, v.id, int64(s.Index), s.User)), nil
}

func (s *ethState) split() split     { return split{s.Index, s.UserSats, s.ExchSats} }
func (o EthStateOffer) split() split { return split{o.Nonce, o.UserSats, o.ExchSats} }

// ------------------------------------------------------------------ opening

// ourKind: a vault on the chain is one with this exchange, with the usual
// waiting time, and nobody has started to leave it.
func ourKind(cv ethChainVault, exch string, delay int64) bool {
	return strings.EqualFold(cv.exchange, exch) && cv.exitDelay == delay && !cv.closed && cv.exitStart == 0
}

// between: a vault on the chain is this wallet's, with this exchange (one that
// isn't known yet: any).
func between(cv ethChainVault, user, exch string) bool {
	return strings.EqualFold(cv.user, user) && (exch == "" || strings.EqualFold(cv.exchange, exch))
}

// sameKeys: the contract has the two sides' own books of one-time keys.
func (p *pqSide) sameKeys(mine, theirs []byte) bool {
	return bytes.Equal(mine, p.book.Key()) && bytes.Equal(theirs, p.theirKey)
}

// ------------------------------------------------------------------ the other side's record

// nextEthStates adds what a record has after this side's own states (which
// can't be told apart from the record's: only their numbers count).
func nextEthStates(own []*ethState, record []ethStateRec) ([]*ethState, error) {
	out := append([]*ethState(nil), own...)
	for _, s := range ethStatesLoad(record) {
		if s.Index < len(out) {
			continue
		}
		if s.Index != len(out) || s.split().short() {
			return nil, errMissing
		}
		out = append(out, s)
	}
	return out, nil
}

// fits: a state doesn't share out more than the vault holds. (A closed one is
// empty.)
func (s split) fits(cv ethChainVault) error {
	if s.short() || s.total() > cv.amount && !cv.closed {
		return errors.New("its newest state doesn't fit the vault")
	}
	return nil
}

// ------------------------------------------------------------------ buying capacity

// capDigest is what a wallet signs when it asks for buying capacity: this much
// for this vault (its name at the exchange, and its contract), together with
// its state number index and no other.
func capDigest(chain, contract, vault string, index int, sats int64) []byte {
	h := sha256.Sum256([]byte(fmt.Sprintf("castlekeep-capacity-v1\n%s\n%s\n%s\n%d\n%d", chain, strings.ToLower(contract), vault, index, sats)))
	return h[:]
}
