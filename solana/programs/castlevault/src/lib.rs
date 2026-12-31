//! CastleVault for Solana: the same rules as `console/contract/CastleVault.sol`.
//!
//! A user locks SOL that only moves when both the user and the exchange sign,
//! or through an exit window. Every trade makes a new state (nonce, the user's
//! share) that both sign. Settling needs a second, separate signature from
//! both, so a signature on an old trade can never be used to settle. During an
//! exit window anyone may submit a signed state, but only a newer one than any
//! before. If nobody does, each side gets back what it put in.
//!
//! What Solana does differently, and what this program does about it:
//!
//! - A vault is an account of its own at an address made from the user, the
//!   exchange and a number. Once it's over it can be removed to give its
//!   deposit back, and then the same number could be opened again. So the
//!   slot it was opened in is part of every signed message: signatures from
//!   the first one mean nothing to the second.
//! - Programs can't check a signature themselves cheaply. The transaction
//!   carries a call to Solana's own Ed25519 program right before this one, and
//!   `both_signed` checks that it's exactly the call this program expects.
//! - One payment that can't be made undoes a whole transaction. So each side
//!   is paid by its own step (`pay`): what one side does to its address can't
//!   hold up the other side's money.
//! - An ended vault stays readable for one more exit window, so the user, the
//!   exchange and a watchtower can all see how it ended.
//!
//! TEST NETWORKS ONLY. Not audited.

use pinocchio::{
    cpi::{Seed, Signer},
    entrypoint,
    error::ProgramError,
    sysvars::{clock::Clock, instructions::Instructions, rent::Rent, Sysvar},
    AccountView, Address, ProgramResult,
};
use pinocchio_system::instructions::{Allocate, Assign, Transfer};

entrypoint!(process);

const ED25519: Address = Address::from_str_const("Ed25519SigVerify111111111111111111111111111");

pub const VAULT_SEED: &[u8] = b"vault";
pub const VAULT_LEN: usize = 156;
const TAG: &[u8; 8] = b"CKVAULT1";

const MIN_DELAY: u64 = 60; // seconds
const MAX_DELAY: u64 = 30 * 24 * 3600;

/// Why something was refused. The console knows these numbers (chain_sol.go).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
#[repr(u32)]
pub enum No {
    NothingLocked = 1,
    BadExchange = 2,
    DelayTooShort = 3,
    DelayTooLong = 4,
    WrongAddress = 5,
    AlreadyOpen = 6,
    NoVault = 7,
    Ended = 8,
    ExitRunning = 9,
    NotAParty = 10,
    NotTheExchange = 11,
    NoExit = 12,
    WindowEnded = 13,
    WindowRunning = 14,
    NewerState = 15,
    SplitTooLarge = 16,
    BadSignatures = 17,
    NotEnded = 18,
    AlreadyPaid = 19,
    NotPaidYet = 20,
    TooSoon = 21,
    MustSign = 22,
}

impl From<No> for ProgramError {
    fn from(n: No) -> Self {
        ProgramError::Custom(n as u32)
    }
}

fn need(ok: bool, no: No) -> ProgramResult {
    if ok {
        Ok(())
    } else {
        Err(no.into())
    }
}

// ------------------------------------------------------------- what's kept

const OPEN: u8 = 0;
const SETTLED: u8 = 1; // both signed a settlement
const LEFT: u8 = 2; // an exit window ran out

const USER_PAID: u8 = 1;
const EXCHANGE_PAID: u8 = 2;

/// A vault, as it's kept in its account. Amounts are in lamports, times in seconds.
struct Vault {
    user: [u8; 32],
    exchange: [u8; 32],
    id: u64,
    opened: u64, // the slot it was opened in
    amount: u64, // locked in total
    user_deposit: u64,
    exchange_deposit: u64,
    exit_delay: u64,
    exit_start: u64,  // 0 = no exit requested
    ended: u64,       // 0 = still open
    nonce: u64,       // of the newest state submitted, or the settlement
    user_amount: u64, // the user's share in it
    has_state: bool,
    status: u8,
    paid: u8,
}

fn u64_at(d: &[u8], at: usize) -> u64 {
    let mut b = [0u8; 8];
    b.copy_from_slice(&d[at..at + 8]);
    u64::from_le_bytes(b)
}

fn key_at(d: &[u8], at: usize) -> [u8; 32] {
    let mut b = [0u8; 32];
    b.copy_from_slice(&d[at..at + 32]);
    b
}

impl Vault {
    /// Reads a vault. Only this program can write to an account it owns, so
    /// the owner, the length and the tag say it's one of ours.
    fn load(program: &Address, a: &AccountView) -> Result<Vault, ProgramError> {
        need(a.owned_by(program) && a.data_len() == VAULT_LEN, No::NoVault)?;
        let d = a.try_borrow()?;
        need(&d[..8] == TAG, No::NoVault)?;
        Ok(Vault {
            user: key_at(&d, 8),
            exchange: key_at(&d, 40),
            id: u64_at(&d, 72),
            opened: u64_at(&d, 80),
            amount: u64_at(&d, 88),
            user_deposit: u64_at(&d, 96),
            exchange_deposit: u64_at(&d, 104),
            exit_delay: u64_at(&d, 112),
            exit_start: u64_at(&d, 120),
            ended: u64_at(&d, 128),
            nonce: u64_at(&d, 136),
            user_amount: u64_at(&d, 144),
            has_state: d[152] != 0,
            status: d[153],
            paid: d[154],
        })
    }

    fn save(&self, a: &mut AccountView) -> ProgramResult {
        let mut d = a.try_borrow_mut()?;
        d[..8].copy_from_slice(TAG);
        d[8..40].copy_from_slice(&self.user);
        d[40..72].copy_from_slice(&self.exchange);
        let numbers = [
            self.id,
            self.opened,
            self.amount,
            self.user_deposit,
            self.exchange_deposit,
            self.exit_delay,
            self.exit_start,
            self.ended,
            self.nonce,
            self.user_amount,
        ];
        for (i, n) in numbers.iter().enumerate() {
            d[72 + i * 8..80 + i * 8].copy_from_slice(&n.to_le_bytes());
        }
        d[152] = self.has_state as u8;
        d[153] = self.status;
        d[154] = self.paid;
        Ok(())
    }

    fn still_open(&self) -> ProgramResult {
        need(self.status == OPEN, No::Ended)
    }

    /// When the exit window ends.
    fn deadline(&self) -> u64 {
        self.exit_start.saturating_add(self.exit_delay)
    }

    /// Ends the vault with this split. Paying it out is `pay`.
    fn end(&mut self, status: u8, now: u64, nonce: u64, user_amount: u64) {
        self.status = status;
        self.ended = now;
        self.nonce = nonce;
        self.user_amount = user_amount;
    }
}

fn now() -> Result<(u64, u64), ProgramError> {
    let c = Clock::get()?;
    let t = u64::try_from(c.unix_timestamp).map_err(|_| ProgramError::UnsupportedSysvar)?;
    need(t > 0, No::TooSoon)?;
    Ok((c.slot, t))
}

// -------------------------------------------------------------- signatures

const PREFIX_STATE: &[u8] = b"castlekeep-state";
const PREFIX_SETTLE: &[u8] = b"castlekeep-settle";
const MSG_MOST: usize = 17 + 32 + 3 * 8;

// Where things are in the Ed25519 call: its header, both keys, both
// signatures, then the one message both signed.
const AT_KEYS: usize = 2 + 2 * 14;
const AT_SIGS: usize = AT_KEYS + 2 * 32;
const AT_MSG: usize = AT_SIGS + 2 * 64;

/// Checks that the instruction right before this one is a call to Solana's
/// Ed25519 program that checked the user's and the exchange's signatures on
/// exactly this message. Every offset in that call has to be the one written
/// here and point into the call itself (0xffff): a call that checks one thing
/// and shows another is a known way to fool programs. If a signature is wrong
/// the network refuses the whole transaction before this runs.
fn both_signed(
    v: &Vault,
    vault: &Address,
    instructions: &AccountView,
    prefix: &[u8],
    nonce: u64,
    user_amount: u64,
) -> ProgramResult {
    let mut msg = [0u8; MSG_MOST];
    let mut n = 0;
    for part in [
        prefix,
        vault.as_ref(),
        &v.opened.to_le_bytes(),
        &nonce.to_le_bytes(),
        &user_amount.to_le_bytes(),
    ] {
        msg[n..n + part.len()].copy_from_slice(part);
        n += part.len();
    }

    let mut head = [0u8; AT_KEYS];
    head[0] = 2; // signatures
    for i in 0..2 {
        let fields = [
            (AT_SIGS + i * 64) as u16,
            u16::MAX,
            (AT_KEYS + i * 32) as u16,
            u16::MAX,
            AT_MSG as u16,
            n as u16,
            u16::MAX,
        ];
        for (j, f) in fields.iter().enumerate() {
            let at = 2 + i * 14 + j * 2;
            head[at..at + 2].copy_from_slice(&f.to_le_bytes());
        }
    }

    let all = Instructions::try_from(instructions)?; // (checks it's the real list)
    let call = all
        .get_instruction_relative(-1)
        .map_err(|_| No::BadSignatures)?;
    let d = call.get_instruction_data();
    need(
        call.get_program_id() == &ED25519
            && d.len() == AT_MSG + n
            && d[..AT_KEYS] == head
            && d[AT_KEYS..AT_KEYS + 32] == v.user
            && d[AT_KEYS + 32..AT_SIGS] == v.exchange
            && d[AT_MSG..] == msg[..n],
        No::BadSignatures,
    )
}

// ------------------------------------------------------------------- steps

/// The first byte says which step, then come its numbers (little-endian).
fn process(program: &Address, accounts: &mut [AccountView], data: &[u8]) -> ProgramResult {
    let (&step, d) = data
        .split_first()
        .ok_or(ProgramError::InvalidInstructionData)?;
    let sized = |n: usize| -> ProgramResult {
        if d.len() == n {
            Ok(())
        } else {
            Err(ProgramError::InvalidInstructionData)
        }
    };
    match (step, accounts) {
        (0, [user, vault, _system, ..]) => {
            sized(32 + 3 * 8)?;
            open(program, user, vault, key_at(d, 0), u64_at(d, 32), u64_at(d, 40), u64_at(d, 48))
        }
        (1, [exchange, vault, _system, ..]) => {
            sized(8)?;
            fund(program, exchange, vault, u64_at(d, 0))
        }
        (2, [vault, instructions, ..]) => {
            sized(16)?;
            settle(program, vault, instructions, u64_at(d, 0), u64_at(d, 8))
        }
        (3, [caller, vault, ..]) => {
            sized(0)?;
            request_exit(program, caller, vault)
        }
        (4, [vault, instructions, ..]) => {
            sized(16)?;
            submit_state(program, vault, instructions, u64_at(d, 0), u64_at(d, 8))
        }
        (5, [vault, ..]) => {
            sized(0)?;
            finalize(program, vault)
        }
        (6, [vault, wallet, ..]) => {
            sized(0)?;
            pay(program, vault, wallet)
        }
        (7, [vault, user, ..]) => {
            sized(0)?;
            remove(program, vault, user)
        }
        (0..=7, _) => Err(ProgramError::NotEnoughAccountKeys),
        _ => Err(ProgramError::InvalidInstructionData),
    }
}

/// The user locks SOL in a new vault with this exchange.
fn open(
    program: &Address,
    user: &mut AccountView,
    vault: &mut AccountView,
    exchange: [u8; 32],
    id: u64,
    exit_delay: u64,
    amount: u64,
) -> ProgramResult {
    need(user.is_signer(), No::MustSign)?;
    need(amount > 0, No::NothingLocked)?;
    let user_key = *user.address().as_array();
    need(exchange != [0u8; 32] && exchange != user_key, No::BadExchange)?;
    need(exit_delay >= MIN_DELAY, No::DelayTooShort)?;
    need(exit_delay <= MAX_DELAY, No::DelayTooLong)?;

    let id_bytes = id.to_le_bytes();
    let (address, bump) =
        Address::find_program_address(&[VAULT_SEED, &user_key, &exchange, &id_bytes], program);
    need(vault.address() == &address, No::WrongAddress)?;
    need(vault.owned_by(&pinocchio_system::ID) && vault.data_len() == 0, No::AlreadyOpen)?;

    // Anyone may have sent the address a little SOL already, which would make
    // the usual "create account" fail. So: top it up, then make it ours.
    let deposit = Rent::get()?.try_minimum_balance(VAULT_LEN)?;
    let lamports = deposit
        .saturating_sub(vault.lamports())
        .checked_add(amount)
        .ok_or(ProgramError::ArithmeticOverflow)?;
    Transfer { from: user, to: vault, lamports }.invoke()?;
    let bump = [bump];
    let seeds = [
        Seed::from(VAULT_SEED),
        Seed::from(&user_key),
        Seed::from(&exchange),
        Seed::from(&id_bytes),
        Seed::from(&bump),
    ];
    let signer = [Signer::from(&seeds)];
    Allocate { account: vault, space: VAULT_LEN as u64 }.invoke_signed(&signer)?;
    Assign { account: vault, owner: program }.invoke_signed(&signer)?;

    let (slot, _) = now()?;
    Vault {
        user: user_key,
        exchange,
        id,
        opened: slot,
        amount,
        user_deposit: amount,
        exchange_deposit: 0,
        exit_delay,
        exit_start: 0,
        ended: 0,
        nonce: 0,
        user_amount: 0,
        has_state: false,
        status: OPEN,
        paid: 0,
    }
    .save(vault)
}

/// The exchange locks its own SOL so the user can buy from it. Each deposit
/// adds to the exchange's side.
fn fund(program: &Address, exchange: &mut AccountView, vault: &mut AccountView, amount: u64) -> ProgramResult {
    let mut v = Vault::load(program, vault)?;
    need(exchange.is_signer(), No::MustSign)?;
    need(exchange.address().as_array() == &v.exchange, No::NotTheExchange)?;
    need(amount > 0, No::NothingLocked)?;
    v.still_open()?;
    need(v.exit_start == 0, No::ExitRunning)?;
    v.exchange_deposit = v
        .exchange_deposit
        .checked_add(amount)
        .ok_or(ProgramError::ArithmeticOverflow)?;
    v.amount = v
        .amount
        .checked_add(amount)
        .ok_or(ProgramError::ArithmeticOverflow)?;
    Transfer { from: exchange, to: vault, lamports: amount }.invoke()?;
    v.save(vault)
}

/// Close together: both signed the settle message for this split.
fn settle(
    program: &Address,
    vault: &mut AccountView,
    instructions: &AccountView,
    nonce: u64,
    user_amount: u64,
) -> ProgramResult {
    let mut v = Vault::load(program, vault)?;
    v.still_open()?;
    need(v.exit_start == 0, No::ExitRunning)?;
    need(user_amount <= v.amount, No::SplitTooLarge)?;
    let (slot, t) = now()?;
    // (Never in the slot it was opened in, so no two vaults at one address
    // can have the same opening slot.)
    need(slot > v.opened, No::TooSoon)?;
    both_signed(&v, vault.address(), instructions, PREFIX_SETTLE, nonce, user_amount)?;
    v.end(SETTLED, t, nonce, user_amount);
    v.save(vault)
}

/// Either side starts the exit window.
fn request_exit(program: &Address, caller: &AccountView, vault: &mut AccountView) -> ProgramResult {
    let mut v = Vault::load(program, vault)?;
    need(caller.is_signer(), No::MustSign)?;
    let who = caller.address().as_array();
    need(who == &v.user || who == &v.exchange, No::NotAParty)?;
    v.still_open()?;
    need(v.exit_start == 0, No::ExitRunning)?;
    v.exit_start = now()?.1;
    v.save(vault)
}

/// During the window anyone may submit a signed state. Only newer ones count.
fn submit_state(
    program: &Address,
    vault: &mut AccountView,
    instructions: &AccountView,
    nonce: u64,
    user_amount: u64,
) -> ProgramResult {
    let mut v = Vault::load(program, vault)?;
    v.still_open()?;
    need(v.exit_start != 0, No::NoExit)?;
    need(now()?.1 < v.deadline(), No::WindowEnded)?;
    need(!v.has_state || nonce > v.nonce, No::NewerState)?;
    need(user_amount <= v.amount, No::SplitTooLarge)?;
    both_signed(&v, vault.address(), instructions, PREFIX_STATE, nonce, user_amount)?;
    v.has_state = true;
    v.nonce = nonce;
    v.user_amount = user_amount;
    v.save(vault)
}

/// After the window: the newest submitted state counts, or with none each side
/// gets its own deposit back.
fn finalize(program: &Address, vault: &mut AccountView) -> ProgramResult {
    let mut v = Vault::load(program, vault)?;
    v.still_open()?;
    need(v.exit_start != 0, No::NoExit)?;
    let t = now()?.1;
    need(t >= v.deadline(), No::WindowRunning)?;
    let user_amount = if v.has_state { v.user_amount } else { v.user_deposit };
    v.end(LEFT, t, v.nonce, user_amount);
    v.save(vault)
}

/// Pays one side of an ended vault, to its own address. Anyone may send it.
fn pay(program: &Address, vault: &mut AccountView, wallet: &mut AccountView) -> ProgramResult {
    let mut v = Vault::load(program, vault)?;
    need(v.status != OPEN, No::NotEnded)?;
    let who = wallet.address().as_array();
    let (side, amount) = if who == &v.user {
        (USER_PAID, v.user_amount)
    } else if who == &v.exchange {
        (EXCHANGE_PAID, v.amount - v.user_amount) // (user_amount <= amount since it ended)
    } else {
        return Err(No::NotAParty.into());
    };
    need(v.paid & side == 0, No::AlreadyPaid)?;
    v.paid |= side;
    v.save(vault)?;
    move_out(vault, wallet, amount)
}

/// Once both sides are paid and one more exit window has passed, the account
/// goes and its deposit (with anything sent there by mistake) goes to the user.
fn remove(program: &Address, vault: &mut AccountView, user: &mut AccountView) -> ProgramResult {
    let v = Vault::load(program, vault)?;
    need(v.status != OPEN, No::NotEnded)?;
    need(user.address().as_array() == &v.user, No::WrongAddress)?;
    need(v.paid == USER_PAID | EXCHANGE_PAID, No::NotPaidYet)?;
    need(now()?.1 >= v.ended.saturating_add(v.exit_delay), No::TooSoon)?;
    let all = vault.lamports();
    move_out(vault, user, all)?;
    vault.close()
}

fn move_out(vault: &mut AccountView, to: &mut AccountView, lamports: u64) -> ProgramResult {
    let left = vault
        .lamports()
        .checked_sub(lamports)
        .ok_or(ProgramError::InsufficientFunds)?;
    let has = to
        .lamports()
        .checked_add(lamports)
        .ok_or(ProgramError::ArithmeticOverflow)?;
    vault.set_lamports(left);
    to.set_lamports(has);
    Ok(())
}
