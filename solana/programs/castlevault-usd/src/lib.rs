//! CastleVault for dollars on Solana: the same vault as `programs/castlevault`,
//! holding a token instead of SOL. The rules, the messages both sides sign and
//! the checks are that program's; read its first lines for why they are what
//! they are. (It's a program of its own, with its own copy of them, because
//! that one is on the network for good and can't be changed.)
//!
//! What's different:
//!
//! - The dollars are in a token account that belongs to the vault (its
//!   "purse"), at an address made from the vault's. Solana's own token program
//!   moves them, and only when this program signs for the vault.
//! - The user may open a vault with nothing in it, since the dollars can come
//!   from the exchange's side when the user buys them there.
//! - `pay` only pays into the usual token account of the user or the exchange
//!   (the "associated" one, where every wallet looks). It has to be there.
//! - The token is made here too: a made-up test dollar at an address made from
//!   this program's. Anyone can make as many as they like (`mint`), so it's
//!   worth nothing. Nobody can freeze it.
//!
//! TEST NETWORKS ONLY. Not audited.

use pinocchio::{
    cpi::{invoke_signed, Seed, Signer},
    entrypoint,
    error::ProgramError,
    instruction::{InstructionAccount, InstructionView},
    sysvars::{clock::Clock, instructions::Instructions, rent::Rent, Sysvar},
    AccountView, Address, ProgramResult,
};
use pinocchio_system::instructions::{Allocate, Assign, Transfer};

entrypoint!(process);

const ED25519: Address = Address::from_str_const("Ed25519SigVerify111111111111111111111111111");
const TOKEN: Address = Address::from_str_const("TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA");
const ASSOCIATED: Address = Address::from_str_const("ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL");

pub const VAULT_SEED: &[u8] = b"vault";
pub const PURSE_SEED: &[u8] = b"purse";
pub const DOLLAR_SEED: &[u8] = b"dollar";
pub const VAULT_LEN: usize = 156;
const TAG: &[u8; 8] = b"CKUSDVT1";

/// The token: 8 decimals, the same steps every amount in Castlekeep is in, so
/// nothing is ever rounded.
pub const DECIMALS: u8 = 8;
/// Made at once, at most: ten million dollars.
pub const MOST: u64 = 10_000_000 * 100_000_000;
const MINT_LEN: usize = 82;
const PURSE_LEN: usize = 165;

const MIN_DELAY: u64 = 60; // seconds
const MAX_DELAY: u64 = 30 * 24 * 3600;

/// Why something was refused. The console knows these numbers (chain_sol.go);
/// up to 22 they're castlevault's. (1 isn't used here: a vault may start empty,
/// and adding nothing to one is refused with it.)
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
    AlreadyMade = 23,
    TooMuch = 24,
    NotEnough = 25,
    NoDollarAccount = 26,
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

/// A vault, as it's kept in its account. Amounts are in the token's smallest part,
/// times in seconds.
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
    bump: u8, // of its address, to sign for it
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
            bump: d[155],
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
        d[155] = self.bump;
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

// ------------------------------------------------------------------ tokens

/// A call to the token program: which one, its number, and the accounts.
fn token<const N: usize>(
    kind: u8,
    amount: Option<u64>,
    metas: [InstructionAccount; N],
    accounts: [&AccountView; N],
    signers: &[Signer],
) -> ProgramResult {
    let mut data = [kind; 9];
    if let Some(n) = amount {
        data[1..].copy_from_slice(&n.to_le_bytes());
    }
    let data = if amount.is_some() { &data[..] } else { &data[..1] };
    invoke_signed(&InstructionView { program_id: &TOKEN, accounts: &metas, data }, &accounts, signers)
}

/// Moves dollars from one token account to another.
fn move_dollars(from: &AccountView, to: &AccountView, by: &AccountView, amount: u64, signers: &[Signer]) -> ProgramResult {
    let metas = [
        InstructionAccount::writable(from.address()),
        InstructionAccount::writable(to.address()),
        InstructionAccount::readonly_signer(by.address()),
    ];
    token(3, Some(amount), metas, [from, to, by], signers)
}

/// A token account: which token it's for, whose it is, and how much is in it.
fn dollars_in(a: &AccountView) -> Result<([u8; 32], [u8; 32], u64), ProgramError> {
    need(a.owned_by(&TOKEN) && a.data_len() == PURSE_LEN, No::NoDollarAccount)?;
    let d = a.try_borrow()?;
    need(d[108] == 1, No::NoDollarAccount)?; // in use, and not frozen
    Ok((key_at(&d, 0), key_at(&d, 32), u64_at(&d, 64)))
}

/// Checks that this is the vault's own purse.
fn is_purse(program: &Address, vault: &AccountView, purse: &AccountView) -> ProgramResult {
    let (address, _) = Address::find_program_address(&[PURSE_SEED, vault.address().as_ref()], program);
    need(purse.address() == &address, No::WrongAddress)
}

/// Checks that `to` is the usual token account of this address, and still its.
fn is_account_of(who: &[u8; 32], mint: &[u8; 32], to: &AccountView) -> ProgramResult {
    let (address, _) = Address::find_program_address(&[who, TOKEN.as_ref(), mint], &ASSOCIATED);
    need(to.address() == &address, No::WrongAddress)?;
    let (_, owner, _) = dollars_in(to)?;
    need(&owner == who, No::NoDollarAccount)
}

/// Checks that somebody has this much, before it's taken from them.
fn can_pay(who: &AccountView, from: &AccountView, mint: &[u8; 32], amount: u64) -> ProgramResult {
    let (of, owner, has) = dollars_in(from)?;
    need(&of == mint && &owner == who.address().as_array(), No::NoDollarAccount)?;
    need(has >= amount, No::NotEnough)
}

/// Makes an account at one of this program's addresses. Anyone may have sent
/// the address a little SOL already, which would make the usual "create
/// account" fail. So: top it up, then make it ours.
fn make(payer: &AccountView, account: &mut AccountView, size: usize, owner: &Address, signer: &[Signer]) -> ProgramResult {
    let lamports = Rent::get()?.try_minimum_balance(size)?.saturating_sub(account.lamports());
    if lamports > 0 {
        Transfer { from: payer, to: account, lamports }.invoke()?;
    }
    Allocate { account, space: size as u64 }.invoke_signed(signer)?;
    Assign { account, owner }.invoke_signed(signer)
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
        (0, [user, vault, purse, from, mint, _system, _token, ..]) => {
            sized(32 + 3 * 8)?;
            let a = Opening { user, vault, purse, from, mint };
            open(program, a, key_at(d, 0), u64_at(d, 32), u64_at(d, 40), u64_at(d, 48))
        }
        (1, [exchange, vault, purse, from, _token, ..]) => {
            sized(8)?;
            fund(program, exchange, vault, purse, from, u64_at(d, 0))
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
        (6, [vault, wallet, purse, to, _token, ..]) => {
            sized(0)?;
            pay(program, vault, wallet, purse, to)
        }
        (7, [vault, user, purse, to, _token, ..]) => {
            sized(0)?;
            remove(program, vault, user, purse, to)
        }
        (8, [payer, mint, _system, _token, ..]) => {
            sized(0)?;
            make_dollar(program, payer, mint)
        }
        (9, [mint, to, _token, ..]) => {
            sized(8)?;
            mint_dollars(program, mint, to, u64_at(d, 0))
        }
        (0..=9, _) => Err(ProgramError::NotEnoughAccountKeys),
        _ => Err(ProgramError::InvalidInstructionData),
    }
}

struct Opening<'a> {
    user: &'a mut AccountView,
    vault: &'a mut AccountView,
    purse: &'a mut AccountView,
    from: &'a mut AccountView,
    mint: &'a mut AccountView,
}

/// The user locks dollars in a new vault with this exchange (or none yet).
fn open(program: &Address, a: Opening, exchange: [u8; 32], id: u64, exit_delay: u64, amount: u64) -> ProgramResult {
    let Opening { user, vault, purse, from, mint } = a;
    need(user.is_signer(), No::MustSign)?;
    let user_key = *user.address().as_array();
    need(exchange != [0u8; 32] && exchange != user_key, No::BadExchange)?;
    need(exit_delay >= MIN_DELAY, No::DelayTooShort)?;
    need(exit_delay <= MAX_DELAY, No::DelayTooLong)?;

    let id_bytes = id.to_le_bytes();
    let (address, bump) =
        Address::find_program_address(&[VAULT_SEED, &user_key, &exchange, &id_bytes], program);
    need(vault.address() == &address, No::WrongAddress)?;
    need(vault.owned_by(&pinocchio_system::ID) && vault.data_len() == 0, No::AlreadyOpen)?;
    let (purse_at, purse_bump) = Address::find_program_address(&[PURSE_SEED, address.as_ref()], program);
    need(purse.address() == &purse_at, No::WrongAddress)?;
    let (dollar, _) = Address::find_program_address(&[DOLLAR_SEED], program);
    need(mint.address() == &dollar, No::WrongAddress)?;
    need(mint.owned_by(&TOKEN), No::NoDollarAccount)?;
    if amount > 0 {
        can_pay(user, from, dollar.as_array(), amount)?;
    }

    let vault_bump = [bump];
    let seeds = [
        Seed::from(VAULT_SEED),
        Seed::from(&user_key),
        Seed::from(&exchange),
        Seed::from(&id_bytes),
        Seed::from(&vault_bump),
    ];
    make(user, vault, VAULT_LEN, program, &[Signer::from(&seeds)])?;
    let purse_bump = [purse_bump];
    let seeds = [Seed::from(PURSE_SEED), Seed::from(address.as_ref()), Seed::from(&purse_bump)];
    make(user, purse, PURSE_LEN, &TOKEN, &[Signer::from(&seeds)])?;
    // The token program's "initialize account": for this token, and the vault's.
    let mut data = [18u8; 33];
    data[1..].copy_from_slice(address.as_ref());
    let metas = [InstructionAccount::writable(purse.address()), InstructionAccount::readonly(mint.address())];
    invoke_signed(&InstructionView { program_id: &TOKEN, accounts: &metas, data: &data }, &[&*purse, &*mint], &[])?;
    if amount > 0 {
        move_dollars(from, purse, user, amount, &[])?;
    }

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
        bump,
    }
    .save(vault)
}

/// The exchange locks its own dollars so the user can buy them. Each deposit
/// adds to the exchange's side.
fn fund(
    program: &Address,
    exchange: &AccountView,
    vault: &mut AccountView,
    purse: &AccountView,
    from: &AccountView,
    amount: u64,
) -> ProgramResult {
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
    is_purse(program, vault, purse)?;
    can_pay(exchange, from, &dollars_in(purse)?.0, amount)?;
    move_dollars(from, purse, exchange, amount, &[])?;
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

/// Pays one side of an ended vault, to its own token account. Anyone may send
/// it. A side that gets nothing doesn't need an account.
fn pay(
    program: &Address,
    vault: &mut AccountView,
    wallet: &AccountView,
    purse: &AccountView,
    to: &AccountView,
) -> ProgramResult {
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
    is_purse(program, vault, purse)?;
    if amount == 0 {
        return Ok(());
    }
    is_account_of(who, &dollars_in(purse)?.0, to)?;
    from_purse(&v, vault, purse, to, amount)
}

/// Takes dollars out of the purse, which only the vault's address can sign for.
fn from_purse(v: &Vault, vault: &AccountView, purse: &AccountView, to: &AccountView, amount: u64) -> ProgramResult {
    signed(v, |signer| move_dollars(purse, to, vault, amount, signer))
}

fn signed(v: &Vault, call: impl FnOnce(&[Signer]) -> ProgramResult) -> ProgramResult {
    let (id, bump) = (v.id.to_le_bytes(), [v.bump]);
    let seeds = [
        Seed::from(VAULT_SEED),
        Seed::from(&v.user),
        Seed::from(&v.exchange),
        Seed::from(&id),
        Seed::from(&bump),
    ];
    call(&[Signer::from(&seeds)])
}

/// Once both sides are paid and one more exit window has passed, both accounts
/// go and the SOL they had to hold goes to the user, with anything sent there
/// by mistake.
fn remove(
    program: &Address,
    vault: &mut AccountView,
    user: &mut AccountView,
    purse: &AccountView,
    to: &AccountView,
) -> ProgramResult {
    let v = Vault::load(program, vault)?;
    need(v.status != OPEN, No::NotEnded)?;
    need(user.address().as_array() == &v.user, No::WrongAddress)?;
    need(v.paid == USER_PAID | EXCHANGE_PAID, No::NotPaidYet)?;
    need(now()?.1 >= v.ended.saturating_add(v.exit_delay), No::TooSoon)?;
    is_purse(program, vault, purse)?;
    let (mint, _, left) = dollars_in(purse)?;
    if left > 0 {
        is_account_of(&v.user, &mint, to)?;
        from_purse(&v, vault, purse, to, left)?;
    }
    // The token program's "close account".
    let metas = [
        InstructionAccount::writable(purse.address()),
        InstructionAccount::writable(user.address()),
        InstructionAccount::readonly_signer(vault.address()),
    ];
    signed(&v, |signer| token(9, None, metas, [purse, &*user, &*vault], signer))?;
    let all = vault.lamports();
    let has = user
        .lamports()
        .checked_add(all)
        .ok_or(ProgramError::ArithmeticOverflow)?;
    vault.set_lamports(0);
    user.set_lamports(has);
    vault.close()
}

/// Makes the test dollar, once. Only this program can make more of it, which
/// it does for anyone.
fn make_dollar(program: &Address, payer: &AccountView, mint: &mut AccountView) -> ProgramResult {
    need(payer.is_signer(), No::MustSign)?;
    let (address, bump) = Address::find_program_address(&[DOLLAR_SEED], program);
    need(mint.address() == &address, No::WrongAddress)?;
    need(mint.owned_by(&pinocchio_system::ID), No::AlreadyMade)?;
    let bump = [bump];
    let seeds = [Seed::from(DOLLAR_SEED), Seed::from(&bump)];
    make(payer, mint, MINT_LEN, &TOKEN, &[Signer::from(&seeds)])?;
    // The token program's "initialize mint": who may make more, and nobody who
    // may freeze accounts.
    let mut data = [0u8; 35];
    data[0] = 20;
    data[1] = DECIMALS;
    data[2..34].copy_from_slice(address.as_ref());
    let metas = [InstructionAccount::writable(mint.address())];
    invoke_signed(&InstructionView { program_id: &TOKEN, accounts: &metas, data: &data }, &[&*mint], &[])
}

/// Makes test dollars, for anyone.
fn mint_dollars(program: &Address, mint: &AccountView, to: &AccountView, amount: u64) -> ProgramResult {
    let (address, bump) = Address::find_program_address(&[DOLLAR_SEED], program);
    need(mint.address() == &address, No::WrongAddress)?;
    need(mint.owned_by(&TOKEN), No::NoDollarAccount)?;
    need(amount <= MOST, No::TooMuch)?;
    dollars_in(to)?;
    let bump = [bump];
    let seeds = [Seed::from(DOLLAR_SEED), Seed::from(&bump)];
    let metas = [
        InstructionAccount::writable(mint.address()),
        InstructionAccount::writable(to.address()),
        InstructionAccount::readonly_signer(mint.address()),
    ];
    token(7, Some(amount), metas, [mint, to, mint], &[Signer::from(&seeds)])
}
