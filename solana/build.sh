#!/bin/sh
# Builds the vault program for Solana, runs its tests, and puts the program
# where the console embeds it (console/contract/CastleVaultSOL.so).
# Run it in Linux or WSL, with Rust and cargo-build-sbf installed (README.md).
set -e
cd "$(dirname "$0")"
PATH="$HOME/.local/share/solana/install/active_release/bin:$HOME/.cargo/bin:$PATH"
CARGO_TARGET_DIR="${CARGO_TARGET_DIR:-$HOME/castlevault-target}"
export PATH CARGO_TARGET_DIR
cargo-build-sbf --manifest-path programs/castlevault/Cargo.toml
cargo-build-sbf --manifest-path programs/accepts-anything/Cargo.toml
cargo test -p castlevault --test vault
new="$CARGO_TARGET_DIR/deploy/castlevault.so"
old=../console/contract/CastleVaultSOL.so
if cmp -s "$new" "$old"; then
	echo "The program is the same as the one the console has."
else
	cp "$new" "$old"
	echo "The program changed: console/contract/CastleVaultSOL.so is new."
fi
