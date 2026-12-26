//! Random steps at the SOL vault program: see ../../hammer.rs.

use castlevault::{VAULT_LEN, VAULT_SEED};

const USD: bool = false;
const SO: &str = "castlevault";
const PURSE_SEED: &[u8] = b"purse"; // (only the dollar program has these two)
const DOLLAR_SEED: &[u8] = b"dollar";

include!("../../hammer.rs");
