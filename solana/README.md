# Castlekeep on Solana

The vault program for Solana. The wallet, the exchange and the watchtower use it (separate programs and
browser wallet). On your computer they run on a small stand-in for Solana, written in Go, that follows the same
rules and can skip time; the program itself has run on a private Solana chain, also with the whole wallet and
exchange on it (`TestSolanaPublic`). It is up on devnet, Solana's public test network. A second program does the same for
dollar vaults. Test networks only. Not audited.

| Path | What it is |
| --- | --- |
| `programs/castlevault/src/lib.rs` | The vault program |
| `programs/castlevault/tests/vault.rs` | Its tests, on a simulated Solana |
| `programs/castlevault-usd/` | The dollar vault program, with a test dollar that anyone can make |
| `programs/accepts-anything/` | For the tests only: a program that says yes to anything |
| `build.sh` | Builds it, runs the tests, puts the result in `console/contract/CastleVaultSOL.so` |
| `../console/chain_sol*.go` | Castlekeep's side in Go: addresses and transactions, the wallet and exchange, the stand-in chain, and the public set-up |

## The rules

The same as the Ethereum contract (`console/contract/CastleVault.sol`):

| Step | Who | What it does |
| --- | --- | --- |
| `open` | User | Locks SOL in a new vault with one exchange |
| `fund` | Exchange | Adds its own SOL, so the user can buy it |
| `settle` | Anyone, with both signatures on a settle message | Ends the vault at once with that split |
| `request_exit` | User or exchange | Starts the exit window |
| `submit_state` | Anyone, with both signatures on a state | Only a newer state replaces an older one |
| `finalize` | Anyone, after the window | The newest state counts; with none, both get their deposits back |
| `pay` | Anyone, once it's ended | Pays one side, to its own address |
| `remove` | Anyone, one more window later | Removes the vault; its deposit goes back to the user |

What's different from Ethereum, and why:

- **Signatures.** A Solana program can't check a signature cheaply. The transaction calls Solana's own
  Ed25519 program right before the vault's step, and the vault checks that this call has exactly the
  expected layout, keys and message. A looser check is a known way to fool programs, so the tests try to.
- **Numbers used again.** A vault's account holds a small deposit (about 0.002 SOL). To give it back,
  the account has to go, and then the same number could be opened again. Every signed message has the
  slot the vault was opened in, so old signatures mean nothing to a new vault.
- **Each side is paid by its own step.** On Solana a payment that can't be made undoes the whole
  transaction. This way one side can't hold up the other side's money.

## Building it (Windows)

1. Install WSL: open Command Prompt as administrator, run `wsl --install`, and restart.
2. In Ubuntu, install a C compiler (`build-essential`, `pkg-config`, `libssl-dev`), Rust (rustup.rs), Solana's
   tools (docs.anza.xyz) and the builder: `cargo install cargo-build-sbf --locked`. The first build
   downloads another 530 MB. Used here: Rust 1.100.1, Solana's tools 4.5.2, cargo-build-sbf 4.6.0.
3. In Ubuntu, in this folder: `sh build.sh`. The tests take a second once they're built.

`SEED=123 cargo test -p castlevault random_steps` runs the random test with other steps.

`build.sh` also hammers both programs for a few seconds (`programs/hammer.rs`): random steps by anyone, several in one transaction, with every
signature there is, compared with the rules written down a second time. For longer, in seconds for each of the two tests:

```
CASTLEKEEP_HAMMER=60 cargo test -p castlevault --test hammer -- --nocapture --test-threads=1
```

`sh mistakes.sh` checks that it would notice: it builds copies of the programs with a mistake put in on purpose, one at a time, and
every one has to be found (a few minutes).

From `console`, on Windows, this starts private Solana chains in WSL, takes vaults through their lives, compares the
stand-in with the real program, and lets the exchange put the program on a chain by itself (about four minutes, because the
shortest exit window is a real one). It expects Ubuntu with a user called `castlekeep`; those parts are
skipped without the tools:

```
go test -run "TestSolana|Solana$" -v -timeout 20m
```

## Other coins worth considering

| Coin or network | Fit | Notes |
| --- | --- | --- |
| **Polygon, Arbitrum, Base, BNB Chain, Avalanche C-Chain** | Excellent | These run the Ethereum Virtual Machine, so `CastleVault.sol` deploys unchanged. Only the RPC URL and chain ID differ. The cheapest way to add five networks. |
| **Stablecoins (USDC, USDT) on those networks** | Good | Extend the contract to hold an ERC-20 token. This could make the cash side of a trade self-custodied too. Swapping coin for stablecoin atomically is the hard part. |
| **Bitcoin Cash** | Possible | Supports timelocks and multisig but not Taproot, so the vault would use older P2SH scripts. |
| **Dogecoin** | Harder | Lacks SegWit and Taproot. Check which timelock opcodes it supports before designing for it. |
| **Cardano** | Possible, different model | Smart contracts are validator scripts (for example, written in Aiken) on a UTXO model. |
| **XRP** | Awkward | No general smart contracts. Would need payment channels, escrow and multisig accounts combined. |
| **Monero** | Not practical | Its privacy design doesn't support the scripts this needs. |
