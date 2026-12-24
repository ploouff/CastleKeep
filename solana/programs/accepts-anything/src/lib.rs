//! For the vault's tests only: a program that says yes to anything. The tests
//! put it where the vault program expects Solana's Ed25519 program, to check
//! that a "signature check" by somebody else's program doesn't count.

use pinocchio::{entrypoint, AccountView, Address, ProgramResult};

entrypoint!(process);

fn process(_: &Address, _: &mut [AccountView], _: &[u8]) -> ProgramResult {
    Ok(())
}
