package basics

import (
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

const WeiPerUnit = 10_000_000_000 // 1e10 wei = 0.00000001 ETH

const (
	USDID   = "usd"      // dollars on Ethereum
	USDCent = Unit / 100 // a cent, in the 1e-8 units every amount is in

	USDStockLow  = 2_000_000 * Unit  // the exchange makes itself more test dollars below this
	USDStockMint = 10_000_000 * Unit // this many at a time
)

// USDNets are the networks that have dollars, and what the dollars there are
// called. Each network's are apart: they're in another contract.
var USDNets = []struct{ Net, ID string }{{"eth", USDID}, {"base", "usdbase"}, {SolID, "usdsol"}}

// IsUSD: this coin is dollars, on any network.
func IsUSD(id string) bool { return NetOf(id) != id }

// NetOf is the network a coin is on: for dollars the one their contract is
// on, for any other coin its own.
func NetOf(id string) string {
	for _, n := range USDNets {
		if n.ID == id {
			return n.Net
		}
	}
	return id
}

const LamportsPerUnit = 10 // 1e9 lamports and 1e8 units to a SOL

const SolVaultLen = 156

const (
	SolID         = "sol"
	WeiPerLamport = WeiPerUnit / LamportsPerUnit

	// What an account has to hold goes by its size. 6960 lamports a byte is what
	// Solana has always asked; its test network asks less by now (2575 on
	// 2026-12-25). The vault program takes what the network says, so these are
	// the most it can be: enough to keep back, never what somebody is told they
	// paid.
	SolSignFee   = 5000                       // lamports for each signature in a transaction
	SolEmptyRent = 128 * 6960                 // the least an address holds, unless it's empty
	SolVaultRent = (128 + SolVaultLen) * 6960 // and a vault, on top of its coins

	// What the wallet keeps back when it locks or sends everything: enough for
	// the address itself and a good number of steps with the vault.
	SolKeep = SolEmptyRent + 40*3*SolSignFee
)

func Xonly(k *btcec.PrivateKey) []byte { return schnorr.SerializePubKey(k.PubKey()) }
