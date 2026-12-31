// Package contract holds the vaults' compiled contracts, exactly as they are on
// the networks: never change these files, make new ones (the .sol sources are
// next to them, compile.js compiles them; the Solana programs come from
// ../solana). Which one is for what: nodes/evm_versions.go.
package contract

import _ "embed"

// Vaults on the EVM chains.
var (
	//go:embed CastleVault2.bin
	Vault string
	//go:embed CastleVaultPQ2.bin
	VaultPQ string // quantum-resistant
	//go:embed CastleVaultUSD.bin
	VaultUSD string // dollars

	// The first ones, for vaults that are still open there.

	//go:embed CastleVault.bin
	VaultOld string
	//go:embed CastleVaultPQ.bin
	VaultPQOld string
)

// The programs on Solana.
var (
	//go:embed CastleVaultSOL.so
	SOL []byte
	//go:embed CastleVaultUSDSOL.so
	USDSOL []byte
)
