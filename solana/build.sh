#!/bin/sh
# Builds the two vault programs for Solana (one holds SOL, the other dollars),
# runs their tests, and puts them where the console embeds them
# (console/contract/CastleVaultSOL.so and CastleVaultUSDSOL.so).
# Run it in Linux or WSL, with Rust and cargo-build-sbf installed (README.md).
set -e
cd "$(dirname "$0")"
PATH="$HOME/.local/share/solana/install/active_release/bin:$HOME/.cargo/bin:$PATH"
CARGO_TARGET_DIR="${CARGO_TARGET_DIR:-$HOME/castlevault-target}"
export PATH CARGO_TARGET_DIR
for p in castlevault castlevault-usd accepts-anything; do
	cargo-build-sbf --manifest-path "programs/$p/Cargo.toml"
done
cargo test -p castlevault --test vault --test hammer
cargo test -p castlevault-usd --test vault --test hammer
put() {
	new="$CARGO_TARGET_DIR/deploy/$1.so"
	old="../console/contract/$2.so"
	if cmp -s "$new" "$old"; then
		echo "$1 is the same as the one the console has."
	else
		cp "$new" "$old"
		echo "$1 changed: console/contract/$2.so is new."
	fi
}
put castlevault CastleVaultSOL
put castlevault_usd CastleVaultUSDSOL
