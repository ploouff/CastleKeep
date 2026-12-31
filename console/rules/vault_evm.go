package rules

import (
	"fmt"
	"math/big"
	"strings"

	"castlekeep-console/nodes"
)

type EthState struct {
	Index    int
	Label    string
	UserSats int64
	ExchSats int64
	Height   int64
	UserSig  []byte // 65 bytes r||s||v
	ExchSig  []byte
}

const CapacityFeeBps = 20 // 0.2% of the locked amount

func CapacityFee(sats int64) int64 { return sats * CapacityFeeBps / 10_000 }

const PQExitPage = PQPages - 1 // kept for the exit request

// PQSide is one side's part of a quantum-resistant vault.
type PQSide struct {
	Book     *PQBook // this side's one-time keys
	TheirKey []byte  // the other side's book key, as the contract records it
	TheirMax int     // the highest page of theirs seen so far (-1: none)
	Synced   bool    // wallet: pages checked with the exchange since loading
}

// EthVaultKey is how both programs name an EVM vault in messages: its number
// on CastleVault, or "q" and its number on CastleVaultPQ.
func EthVaultKey(pq bool, id *big.Int) string {
	if pq {
		return "q" + id.String()
	}
	return id.String()
}

func ParseEthVault(chain, s string) (pq bool, id *big.Int, ok bool) {
	pq = !nodes.IsSol(chain) && strings.HasPrefix(s, "q")
	if pq {
		s = s[1:]
	}
	id, ok = nodes.VaultNumber(chain, s)
	return pq, id, ok
}

// OfferMark says which split of an EVM vault an offer is for.
func OfferMark(index int, user int64) []byte { return []byte(fmt.Sprintf("%d/%d", index, user)) }
