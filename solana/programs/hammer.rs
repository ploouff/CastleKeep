// Hammering the two vault programs on a simulated Solana: random steps by
// anyone, up to three in one transaction, with every signature that exists
// (old ones, other vaults', an earlier vault's at the same address, damaged
// ones), at any time. Both programs' tests/hammer.rs include this file.
//
//   - rules: `Rules` is what the programs should do, written down a second
//     time, apart from them. After every transaction the program and the rules
//     have to agree about what was allowed and where every coin is, and at the
//     end every vault can still be emptied by one side alone.
//   - one_honest_side: person 0 keeps to what the console does (its newest
//     state goes in during an exit window), everybody else does anything at
//     all. Its vaults always end with its newest state's share.
//
// They run a few seconds; CASTLEKEEP_HAMMER=600 makes each run 600 seconds on
// every processor. This looks for mistakes, it doesn't prove there are none.

use litesvm::LiteSVM;
use solana_address::Address;
use solana_clock::Clock;
use solana_instruction::{AccountMeta, Instruction};
use solana_keypair::Keypair;
use solana_message::Message;
use solana_signer::Signer;
use solana_transaction::Transaction;
use std::collections::BTreeMap;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering::Relaxed};
use std::sync::{Mutex, OnceLock};
use std::time::{Duration, Instant};

const SOL: u64 = 1_000_000_000;
const DAY: u64 = 86_400;
const LONGEST: u64 = 30 * DAY;
const SYSTEM: Address = Address::new_from_array([0; 32]);
const ED25519: Address = Address::from_str_const("Ed25519SigVerify111111111111111111111111111");
const LIST: Address = Address::from_str_const("Sysvar1nstructions1111111111111111111111111");
const TOKEN: Address = Address::from_str_const("TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA");
const ASSOCIATED: Address = Address::from_str_const("ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL");
const PROGRAM: Address = Address::new_from_array([7; 32]);
const PURSE_LEN: usize = 165;

const PEOPLE: usize = 5; // 0 is the honest one, when there is one
const NOBODY: usize = PEOPLE; // the address that's all zeros
const IDS: u64 = 3;

struct Rnd(u64);

impl Rnd {
    fn next(&mut self) -> u64 {
        self.0 = self.0.wrapping_add(0x9e3779b97f4a7c15);
        let mut z = self.0;
        z = (z ^ (z >> 30)).wrapping_mul(0xbf58476d1ce4e5b9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94d049bb133111eb);
        z ^ (z >> 31)
    }
    fn below(&mut self, n: u64) -> u64 {
        self.next() % n
    }
    fn who(&mut self) -> usize {
        self.below(PEOPLE as u64) as usize
    }
    fn one_in(&mut self, n: u64) -> bool {
        self.below(n) == 0
    }
    fn of<T: Copy>(&mut self, all: &[T]) -> T {
        all[self.below(all.len() as u64) as usize]
    }
}

/// Which vault: its address is made from these three.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
struct Spot {
    user: usize,
    exch: usize,
    id: u64,
}

struct Known {
    keys: Vec<Keypair>,
    people: Vec<Address>, // and NOBODY
    other: Address,       // pays every fee
    dollar: Address,
    accounts: Vec<Address>, // everybody's dollars, then other's, then a second account of everybody's (always empty)
    spots: BTreeMap<Spot, (Address, Address)>,
    vault_rent: u64,
    purse_rent: u64,
}

fn known() -> &'static Known {
    static K: OnceLock<Known> = OnceLock::new();
    K.get_or_init(|| {
        let keys: Vec<Keypair> = (0..PEOPLE).map(|i| Keypair::new_from_array([i as u8 + 1; 32])).collect();
        let mut people: Vec<Address> = keys.iter().map(|k| k.pubkey()).collect();
        people.push(SYSTEM);
        let other = Keypair::new_from_array([99; 32]).pubkey();
        let dollar = Address::find_program_address(&[DOLLAR_SEED], &PROGRAM).0;
        let accounts = people[..PEOPLE]
            .iter()
            .chain([&other])
            .map(|p| Address::find_program_address(&[p.as_ref(), TOKEN.as_ref(), dollar.as_ref()], &ASSOCIATED).0)
            .chain((0..PEOPLE).map(|i| Address::new_from_array([100 + i as u8; 32])))
            .collect();
        let mut spots = BTreeMap::new();
        for user in 0..PEOPLE {
            for exch in 0..=PEOPLE {
                for id in 0..IDS {
                    let seeds: [&[u8]; 4] = [VAULT_SEED, people[user].as_ref(), people[exch].as_ref(), &id.to_le_bytes()];
                    let v = Address::find_program_address(&seeds, &PROGRAM).0;
                    let p = Address::find_program_address(&[PURSE_SEED, v.as_ref()], &PROGRAM).0;
                    spots.insert(Spot { user, exch, id }, (v, p));
                }
            }
        }
        let svm = LiteSVM::new();
        let rent = |n| svm.minimum_balance_for_rent_exemption(n);
        Known { keys, people, other, dollar, accounts, spots, vault_rent: rent(VAULT_LEN), purse_rent: rent(PURSE_LEN) }
    })
}

// ------------------------------------------------------------------ the rules

/// A vault as the program keeps it.
#[derive(Clone, Copy, Debug, PartialEq, Default)]
struct Life {
    opened: u64,
    amount: u64,
    user_put: u64,
    exch_put: u64,
    delay: u64,
    exit: u64,
    ended: u64,
    nonce: u64,
    user_amount: u64,
    has_state: bool,
    status: u8, // 0 open, 1 settled, 2 left
    paid: u8,
}

/// What two signatures in a transaction are for, and who made them.
#[derive(Clone, Copy, Debug, PartialEq)]
struct Shown {
    settle: bool,
    at: Spot,
    opened: u64,
    nonce: u64,
    amount: u64,
    by: (usize, usize),
    bent: u8, // 0 = as it should be
}

#[derive(Clone, Debug)]
enum Op {
    Open { at: Spot, delay: u64, amount: u64, signed: bool, elsewhere: bool },
    Fund { by: usize, at: Spot, amount: u64, signed: bool },
    Split { settle: bool, at: Spot, nonce: u64, amount: u64, shown: Shown },
    Exit { by: usize, at: Spot, signed: bool },
    Finalize { at: Spot },
    Pay { at: Spot, to: usize, purse: Spot, account: usize },
    Remove { at: Spot, to: usize, purse: Spot, account: usize },
    Gift { at: Spot, amount: u64, what: u8 }, // 0 SOL to the vault, 1 SOL to its purse, 2 dollars
    Junk { at: Spot, data: Vec<u8> },
}

#[derive(Clone)]
struct Rules {
    now: u64,
    slot: u64,
    coins: [u64; PEOPLE],
    dollars: [u64; PEOPLE],
    lives: BTreeMap<Spot, Life>,
    sol: BTreeMap<Spot, u64>,       // at each vault's address
    purse_sol: BTreeMap<Spot, u64>, // at its purse's (dollars only)
    purse: BTreeMap<Spot, u64>,     // the dollars in it
}

impl Rules {
    /// A transaction: all of its steps, or none.
    fn all(&mut self, ops: &[Op]) -> bool {
        let was = self.clone();
        // Who signed for one step has signed for all of them.
        let mut signers = [false; PEOPLE];
        for o in ops {
            match o {
                Op::Open { at, signed: true, .. } => signers[at.user] = true,
                Op::Fund { by, signed: true, .. } | Op::Exit { by, signed: true, .. } => signers[*by] = true,
                _ => {}
            }
        }
        if ops.iter().all(|o| self.one(o, &signers)) {
            return true;
        }
        *self = was;
        false
    }

    fn one(&mut self, op: &Op, signers: &[bool; PEOPLE]) -> bool {
        let k = known();
        match *op {
            Op::Open { at, delay, amount, elsewhere, .. } => {
                if !signers[at.user] || elsewhere || at.exch == NOBODY || at.exch == at.user || self.lives.contains_key(&at) {
                    return false;
                }
                if !(60..=LONGEST).contains(&delay) || !USD && amount == 0 {
                    return false;
                }
                let sol = self.sol.entry(at).or_default();
                let top = k.vault_rent.saturating_sub(*sol);
                if USD {
                    let purse = self.purse_sol.entry(at).or_default();
                    let more = k.purse_rent.saturating_sub(*purse);
                    if self.dollars[at.user] < amount || self.coins[at.user] < top + more {
                        return false;
                    }
                    *sol += top;
                    *purse += more;
                    self.coins[at.user] -= top + more;
                    self.dollars[at.user] -= amount;
                    *self.purse.entry(at).or_default() += amount;
                } else {
                    match top.checked_add(amount) {
                        Some(all) if all <= self.coins[at.user] => {
                            *sol += all;
                            self.coins[at.user] -= all;
                        }
                        _ => return false,
                    }
                }
                self.lives.insert(at, Life { opened: self.slot, amount, user_put: amount, delay, ..Life::default() });
                true
            }
            Op::Fund { by, at, amount, .. } => {
                let Some(v) = self.lives.get_mut(&at) else { return false };
                let has = if USD { &mut self.dollars[by] } else { &mut self.coins[by] };
                if !signers[by] || by != at.exch || amount == 0 || v.status != 0 || v.exit != 0 || *has < amount {
                    return false;
                }
                *has -= amount;
                *if USD { &mut self.purse } else { &mut self.sol }.get_mut(&at).unwrap() += amount;
                v.exch_put += amount;
                v.amount += amount;
                true
            }
            Op::Split { settle, at, nonce, amount, shown } => {
                let Some(v) = self.lives.get_mut(&at) else { return false };
                let good = Shown { settle, at, opened: v.opened, nonce, amount, by: (at.user, at.exch), bent: 0 };
                if v.status != 0 || amount > v.amount || shown != good {
                    return false;
                }
                if settle {
                    if v.exit != 0 || self.slot <= v.opened {
                        return false;
                    }
                    (v.status, v.ended) = (1, self.now);
                } else {
                    if v.exit == 0 || self.now >= v.exit + v.delay || v.has_state && nonce <= v.nonce {
                        return false;
                    }
                    v.has_state = true;
                }
                (v.nonce, v.user_amount) = (nonce, amount);
                true
            }
            Op::Exit { by, at, .. } => {
                let Some(v) = self.lives.get_mut(&at) else { return false };
                if !signers[by] || by != at.user && by != at.exch || v.status != 0 || v.exit != 0 {
                    return false;
                }
                v.exit = self.now;
                true
            }
            Op::Finalize { at } => {
                let Some(v) = self.lives.get_mut(&at) else { return false };
                if v.status != 0 || v.exit == 0 || self.now < v.exit + v.delay {
                    return false;
                }
                if !v.has_state {
                    v.user_amount = v.user_put;
                }
                (v.status, v.ended) = (2, self.now);
                true
            }
            Op::Pay { at, to, purse, account } => {
                let Some(v) = self.lives.get_mut(&at) else { return false };
                let (side, amount) = match to {
                    _ if to == at.user => (1, v.user_amount),
                    _ if to == at.exch => (2, v.amount - v.user_amount.min(v.amount)),
                    _ => return false,
                };
                if v.status == 0 || v.paid & side != 0 {
                    return false;
                }
                v.paid |= side;
                if USD {
                    if purse != at || amount > 0 && account != to {
                        return false;
                    }
                    *self.purse.get_mut(&at).unwrap() -= amount;
                    self.dollars[to] += amount;
                } else {
                    *self.sol.get_mut(&at).unwrap() -= amount;
                    self.coins[to] += amount;
                }
                true
            }
            Op::Remove { at, to, purse, account } => {
                let Some(v) = self.lives.get(&at) else { return false };
                if v.status == 0 || to != at.user || v.paid != 3 || self.now < v.ended + v.delay {
                    return false;
                }
                if USD {
                    let left = self.purse[&at];
                    if purse != at || left > 0 && account != to {
                        return false;
                    }
                    self.dollars[to] += left;
                    self.purse.remove(&at);
                    self.coins[to] += self.purse_sol.remove(&at).unwrap();
                }
                self.coins[to] += self.sol.remove(&at).unwrap();
                self.lives.remove(&at);
                true
            }
            Op::Gift { at, amount, what } => {
                match what {
                    0 => *self.sol.entry(at).or_default() += amount,
                    1 => *self.purse_sol.entry(at).or_default() += amount,
                    _ if !self.lives.contains_key(&at) => return false,
                    _ => *self.purse.get_mut(&at).unwrap() += amount,
                }
                true
            }
            Op::Junk { .. } => false,
        }
    }
}

// ---------------------------------------------------------------- the program

fn built() -> Vec<u8> {
    if let Ok(path) = std::env::var("CASTLEKEEP_HAMMER_SO") {
        return std::fs::read(path).expect("the program to try"); // (one with a mistake in it, for instance)
    }
    let dir = std::env::var("CARGO_TARGET_DIR").unwrap_or_else(|_| "../../target".into());
    std::fs::read(format!("{dir}/deploy/{SO}.so")).expect("build the programs first (cargo-build-sbf)")
}

fn ix(data: Vec<u8>, accounts: Vec<AccountMeta>) -> Instruction {
    Instruction { program_id: PROGRAM, accounts, data }
}

fn send(svm: &mut LiteSVM, ixs: &[Instruction]) -> Result<(), String> {
    let msg = Message::new_with_blockhash(ixs, Some(&known().other), &svm.latest_blockhash());
    match svm.send_transaction(Transaction::new_unsigned(msg)) {
        Ok(_) => Ok(()),
        Err(f) => Err(format!("{:?}", f.err)),
    }
}

/// A new network, with everybody's coins. (Made once, then copied.)
fn fresh() -> LiteSVM {
    let k = known();
    let mut svm = LiteSVM::new().with_sigverify(false).with_transaction_history(0);
    svm.add_program(PROGRAM, &built()).unwrap();
    for who in k.people[..PEOPLE].iter().chain([&k.other]) {
        svm.airdrop(who, 100_000 * SOL).unwrap();
    }
    let mut c = svm.get_sysvar::<Clock>();
    (c.unix_timestamp, c.slot) = (1_700_000_000, 1000);
    svm.set_sysvar(&c);
    if USD {
        let system = AccountMeta::new_readonly(SYSTEM, false);
        let token = AccountMeta::new_readonly(TOKEN, false);
        let (payer, dollar) = (AccountMeta::new(k.other, true), AccountMeta::new(k.dollar, false));
        send(&mut svm, &[ix(vec![8], vec![payer.clone(), dollar.clone(), system.clone(), token.clone()])]).unwrap();
        for (who, account) in k.people[..PEOPLE].iter().chain([&k.other]).zip(&k.accounts) {
            let to = AccountMeta::new(*account, false);
            let accounts =
                vec![payer.clone(), to.clone(), AccountMeta::new_readonly(*who, false), dollar.clone(), system.clone(), token.clone()];
            let make = Instruction { program_id: ASSOCIATED, accounts, data: vec![1] };
            let mut d = vec![9u8];
            d.extend((10_000_000 * 100_000_000u64).to_le_bytes());
            send(&mut svm, &[make, ix(d, vec![dollar.clone(), to, token.clone()])]).unwrap();
        }
        for i in 0..PEOPLE {
            let mut second = svm.get_account(&k.accounts[i]).unwrap();
            second.data[64..72].fill(0);
            svm.set_account(k.accounts[PEOPLE + 1 + i], second).unwrap();
        }
    }
    svm
}

fn dollars(svm: &LiteSVM, a: &Address) -> u64 {
    match svm.get_account(a) {
        Some(a) if a.data.len() == PURSE_LEN => u64::from_le_bytes(a.data[64..72].try_into().unwrap()),
        _ => 0,
    }
}

fn life(svm: &LiteSVM, at: &Address) -> Option<Life> {
    let a = svm.get_account(at)?;
    if a.owner != PROGRAM {
        return None;
    }
    let d = a.data;
    let n = |at: usize| u64::from_le_bytes(d[at..at + 8].try_into().unwrap());
    Some(Life {
        opened: n(80),
        amount: n(88),
        user_put: n(96),
        exch_put: n(104),
        delay: n(112),
        exit: n(120),
        ended: n(128),
        nonce: n(136),
        user_amount: n(144),
        has_state: d[152] == 1,
        status: d[153],
        paid: d[154],
    })
}

/// The Ed25519 call and the message in it.
fn signatures(s: &Shown) -> Instruction {
    let k = known();
    let mut msg = if s.settle { b"castlekeep-settle".to_vec() } else { b"castlekeep-state".to_vec() };
    msg.extend(k.spots[&s.at].0.as_ref());
    [s.opened, s.nonce, s.amount].iter().for_each(|n| msg.extend(n.to_le_bytes()));
    let sign = |who: usize| -> [u8; 64] {
        if who == NOBODY {
            return [0; 64];
        }
        k.keys[who].sign_message(&msg).as_ref().try_into().unwrap()
    };
    let mut d = vec![2u8, 0];
    for i in 0..2u16 {
        for f in [94 + i * 64, u16::MAX, 30 + i * 32, u16::MAX, 222, msg.len() as u16, u16::MAX] {
            d.extend(f.to_le_bytes());
        }
    }
    [s.by.0, s.by.1].iter().for_each(|w| d.extend(k.people[*w].as_ref()));
    [s.by.0, s.by.1].iter().for_each(|w| d.extend(sign(*w)));
    d.extend(&msg);
    match s.bent {
        0 | 7 => {}
        1 => d[94 + 7] ^= 1, // the user's signature
        2 => d[158 + 40] ^= 4,
        3 => d[0] = 1, // only the first one is looked at
        4 => d[0] = 0,
        5 => d.push(0),
        // The second signature is really checked as the first one, over again.
        6 => {
            let first: Vec<u8> = d[2..16].to_vec();
            d[16..30].copy_from_slice(&first);
        }
        _ => {
            let at = 2 + 2 * (s.nonce as usize % 14); // one of the offsets
            d[at] ^= 1;
        }
    }
    Instruction { program_id: ED25519, accounts: vec![], data: d }
}

fn steps(op: &Op) -> Vec<Instruction> {
    let k = known();
    let write = |a: Address| AccountMeta::new(a, false);
    let read = |a: Address| AccountMeta::new_readonly(a, false);
    let numbers = |step: u8, n: &[u64]| {
        let mut d = vec![step];
        n.iter().for_each(|n| d.extend(n.to_le_bytes()));
        d
    };
    let out = |at: &Spot, to: usize, purse: &Spot, account: usize| {
        let mut a = vec![write(k.spots[at].0), write(k.people[to])];
        if USD {
            a.extend([write(k.spots[purse].1), write(k.accounts[account]), read(TOKEN)]);
        }
        a
    };
    match op {
        Op::Open { at, delay, amount, signed, elsewhere } => {
            let place = if *elsewhere { Spot { id: (at.id + 1) % IDS, ..*at } } else { *at };
            let mut d = vec![0u8];
            d.extend(k.people[at.exch].as_ref());
            [at.id, *delay, *amount].iter().for_each(|n| d.extend(n.to_le_bytes()));
            let mut a = vec![AccountMeta::new(k.people[at.user], *signed), write(k.spots[&place].0)];
            if USD {
                a.extend([write(k.spots[&place].1), write(k.accounts[at.user]), read(k.dollar), read(SYSTEM), read(TOKEN)]);
            } else {
                a.push(read(SYSTEM));
            }
            vec![ix(d, a)]
        }
        Op::Fund { by, at, amount, signed } => {
            let mut a = vec![AccountMeta::new(k.people[*by], *signed), write(k.spots[at].0)];
            if USD {
                a.extend([write(k.spots[at].1), write(k.accounts[*by]), read(TOKEN)]);
            } else {
                a.push(read(SYSTEM));
            }
            vec![ix(numbers(1, &[*amount]), a)]
        }
        Op::Split { settle, at, nonce, amount, shown } => {
            let mine = ix(numbers(if *settle { 2 } else { 4 }, &[*nonce, *amount]), vec![write(k.spots[at].0), read(LIST)]);
            if shown.bent == 7 {
                return vec![mine, signatures(shown)]; // (after it instead of before)
            }
            vec![signatures(shown), mine]
        }
        Op::Exit { by, at, signed } => {
            vec![ix(vec![3], vec![AccountMeta::new_readonly(k.people[*by], *signed), write(k.spots[at].0)])]
        }
        Op::Finalize { at } => vec![ix(vec![5], vec![write(k.spots[at].0)])],
        Op::Pay { at, to, purse, account } => vec![ix(vec![6], out(at, *to, purse, *account))],
        Op::Remove { at, to, purse, account } => vec![ix(vec![7], out(at, *to, purse, *account))],
        Op::Gift { at, amount, what } => {
            let (v, p) = k.spots[at];
            let from = AccountMeta::new(k.other, true);
            if *what == 2 {
                let mut d = vec![3u8];
                d.extend(amount.to_le_bytes());
                return vec![Instruction { program_id: TOKEN, accounts: vec![write(k.accounts[PEOPLE]), write(p), from], data: d }];
            }
            let mut d = vec![2u8, 0, 0, 0];
            d.extend(amount.to_le_bytes());
            let to = write(if *what == 0 { v } else { p });
            vec![Instruction { program_id: SYSTEM, accounts: vec![from, to], data: d }]
        }
        Op::Junk { at, data } => {
            let mut a = vec![AccountMeta::new(k.people[at.user], true)];
            a.extend(out(at, at.user, at, at.user));
            vec![ix(data.clone(), a)]
        }
    }
}

// ------------------------------------------------------------------- the game

/// What the honest one knows of a vault of its own.
#[derive(Clone, Default)]
struct Mine {
    have: Vec<(u64, u64)>,    // states signed by both that it holds (number, the user's share)
    maybe: Option<(u64, u64)>, // one it signed and never got back
    next: u64,
    done: bool,    // it signed a settlement: no more trades
    checked: bool, // it ended, and rightly
}

struct Game {
    svm: LiteSVM,
    r: Rules,
    rnd: Rnd,
    story: Vec<String>,
    lives: Vec<(Spot, u64)>, // every vault there was, and when it was opened
    honest: bool,
    mine: BTreeMap<(Spot, u64), Mine>,
    signed: Vec<Shown>, // everything the honest one signed
    start: u64,         // everybody's coins together
    gifts: u64,
    tries: u64,
    done: u64,
}

impl Game {
    fn new(base: &LiteSVM, seed: u64, honest: bool) -> Game {
        let k = known();
        let c = base.get_sysvar::<Clock>();
        let mut coins = [0; PEOPLE];
        let mut has = [0; PEOPLE];
        for i in 0..PEOPLE {
            coins[i] = base.get_balance(&k.people[i]).unwrap();
            has[i] = if USD { dollars(base, &k.accounts[i]) } else { 0 };
        }
        let empty = BTreeMap::new;
        Game {
            svm: base.clone(),
            r: Rules {
                now: c.unix_timestamp as u64,
                slot: c.slot,
                coins,
                dollars: has,
                lives: BTreeMap::new(),
                sol: empty(),
                purse_sol: empty(),
                purse: empty(),
            },
            rnd: Rnd(seed),
            story: vec![],
            lives: vec![],
            honest,
            mine: BTreeMap::new(),
            signed: vec![],
            start: coins.iter().sum(),
            gifts: 0,
            tries: 0,
            done: 0,
        }
    }

    /// Time goes by, and at least one slot with it.
    fn pass(&mut self, secs: u64) {
        self.story.push(format!("{secs} seconds pass"));
        let mut c = self.svm.get_sysvar::<Clock>();
        c.unix_timestamp += secs as i64;
        c.slot += 1 + secs * 2;
        self.svm.set_sysvar(&c);
        (self.r.now, self.r.slot) = (c.unix_timestamp as u64, c.slot);
    }

    /// Sends a transaction, and answers whether it went through. The program
    /// and the rules have to agree.
    fn send(&mut self, ops: &[Op]) -> Result<bool, String> {
        self.tries += 1;
        self.story.push(format!("{ops:?}"));
        let before = self.r.lives.clone();
        let want = self.r.all(ops);
        let ixs: Vec<Instruction> = ops.iter().flat_map(steps).collect();
        let got = send(&mut self.svm, &ixs);
        if got.is_ok() != want {
            return Err(format!("the rules say {want}, the program {got:?}"));
        }
        if want {
            self.done += 1;
            for o in ops {
                if let Op::Gift { amount, what: 0 | 1, .. } = o {
                    self.gifts += amount;
                }
            }
            for (at, v) in &self.r.lives {
                if before.get(at).map(|b| b.opened) != Some(v.opened) {
                    self.lives.push((*at, v.opened));
                }
            }
        }
        for o in ops {
            let at = match o {
                Op::Open { at, .. } | Op::Fund { at, .. } | Op::Split { at, .. } | Op::Exit { at, .. } => at,
                Op::Finalize { at } | Op::Pay { at, .. } | Op::Remove { at, .. } | Op::Gift { at, .. } | Op::Junk { at, .. } => at,
            };
            self.same(at)?;
            self.has(at.user)?;
            if at.exch < PEOPLE {
                self.has(at.exch)?;
            }
        }
        if self.honest {
            self.ended_well()?;
        }
        Ok(want)
    }

    fn same(&self, at: &Spot) -> Result<(), String> {
        let (v, p) = known().spots[at];
        let (got, want) = (life(&self.svm, &v), self.r.lives.get(at).copied());
        if got != want {
            return Err(format!("{at:?} is {got:?}, the rules say {want:?}"));
        }
        let of = |m: &BTreeMap<Spot, u64>| m.get(at).copied().unwrap_or(0);
        let sol = |a| self.svm.get_balance(a).unwrap_or(0);
        let got = [sol(&v), if USD { sol(&p) } else { 0 }, if USD { dollars(&self.svm, &p) } else { 0 }];
        let want = [of(&self.r.sol), of(&self.r.purse_sol), of(&self.r.purse)];
        if got != want {
            return Err(format!("{at:?} holds {got:?} (SOL, its purse's SOL, dollars), the rules say {want:?}"));
        }
        // Whatever the rules say: it can pay what it still owes.
        if let Some(v) = self.r.lives.get(at) {
            let owes = match v.status {
                0 => v.amount,
                _ => (if v.paid & 1 == 0 { v.user_amount } else { 0 }) + (if v.paid & 2 == 0 { v.amount - v.user_amount } else { 0 }),
            };
            if (if USD { got[2] } else { got[0] - known().vault_rent }) < owes {
                return Err(format!("{at:?} owes {owes} and holds {got:?}"));
            }
        }
        Ok(())
    }

    fn has(&self, who: usize) -> Result<(), String> {
        let k = known();
        let got = (self.svm.get_balance(&k.people[who]).unwrap(), if USD { dollars(&self.svm, &k.accounts[who]) } else { 0 });
        let want = (self.r.coins[who], self.r.dollars[who]);
        if got != want {
            return Err(format!("{who} has {got:?} (SOL, dollars), the rules say {want:?}"));
        }
        Ok(())
    }

    /// Everybody and everything, and no coin made or lost.
    fn everything(&self) -> Result<(), String> {
        for at in known().spots.keys() {
            self.same(at)?;
        }
        for who in 0..PEOPLE {
            self.has(who)?;
        }
        let k = known();
        let sol = |a| self.svm.get_balance(a).unwrap_or(0);
        let all: u64 = k.people[..PEOPLE].iter().map(sol).sum::<u64>()
            + k.spots.values().map(|(v, p)| sol(v) + if USD { sol(p) } else { 0 }).sum::<u64>();
        if all != self.start + self.gifts {
            return Err(format!("there's {all} of SOL, and there should be {}", self.start + self.gifts));
        }
        Ok(())
    }

    // ------------------------------------------------------------- the moves

    fn spot(&mut self) -> Spot {
        if !self.r.lives.is_empty() && !self.rnd.one_in(15) {
            let n = self.rnd.below(self.r.lives.len() as u64) as usize;
            return *self.r.lives.keys().nth(n).unwrap();
        }
        let exch = if self.rnd.one_in(30) { NOBODY } else { self.rnd.who() };
        Spot { user: self.rnd.who(), exch, id: self.rnd.below(IDS) }
    }

    fn amount(&mut self, most: u64) -> u64 {
        match self.rnd.below(9) {
            0 => 0,
            1 => most,
            2 => most.saturating_add(1),
            3 => u64::MAX,
            4 => self.rnd.below(3),
            _ => self.rnd.next() % (most.saturating_add(1)).max(1),
        }
    }

    fn deposit(&mut self) -> u64 {
        match self.rnd.below(12) {
            0 => 0,
            1 => 1,
            2 => u64::MAX - self.rnd.below(3),
            _ => 1 + self.rnd.below(50 * SOL),
        }
    }

    fn split(&mut self, settle: bool) -> Op {
        let at = self.spot();
        let v = self.r.lives.get(&at).copied().unwrap_or_default();
        // With an honest side, mostly something it really signed.
        if self.honest && !self.signed.is_empty() && self.rnd.below(4) != 0 {
            let s = self.signed[self.rnd.below(self.signed.len() as u64) as usize];
            let settle = if self.rnd.one_in(6) { !s.settle } else { s.settle };
            let nonce = if self.rnd.one_in(10) { s.nonce + 1 } else { s.nonce };
            let amount = if self.rnd.one_in(10) { self.amount(v.amount) } else { s.amount };
            return Op::Split { settle, at: s.at, nonce, amount, shown: s };
        }
        let nonce = match self.rnd.below(12) {
            0 => u64::MAX,
            1 => 0,
            _ => v.nonce.saturating_add(self.rnd.below(3)),
        };
        let amount = self.amount(v.amount);
        let mut s = Shown { settle, at, opened: v.opened, nonce, amount, by: (at.user, at.exch), bent: 0 };
        match self.rnd.below(24) {
            0 => s.settle = !settle,
            1 => s.at = self.spot(),
            2 => s.opened = self.lives.iter().filter(|l| l.0 == at).map(|l| l.1).next().unwrap_or(0), // the first one there
            3 => s.nonce = s.nonce.wrapping_add(1),
            4 => s.amount = self.amount(v.amount),
            5 => s.by = (at.exch, at.user),
            6 => s.by.0 = self.rnd.who(),
            7 => s.by.1 = self.rnd.who(),
            8 => s.by.1 = at.user,
            9..=11 => s.bent = 1 + self.rnd.below(8) as u8,
            _ => {}
        }
        Op::Split { settle, at, nonce, amount, shown: s }
    }

    fn op(&mut self) -> Op {
        let at = self.spot();
        let v = self.r.lives.get(&at).copied().unwrap_or_default();
        let signed = !self.rnd.one_in(20);
        let by = match self.rnd.below(8) {
            0 => self.rnd.who(),
            1..=3 if at.exch < PEOPLE => at.exch,
            _ => at.user,
        };
        let purse = if self.rnd.one_in(15) { self.spot() } else { at };
        let to = if self.rnd.one_in(2) || at.exch == NOBODY { at.user } else { at.exch };
        let to = if self.rnd.one_in(12) { self.rnd.who() } else { to };
        let account = match self.rnd.below(20) {
            0 => self.rnd.who(),
            1 => PEOPLE + 1 + to, // a second one of the right person: money goes to the usual one only
            _ => to,
        };
        let mut n = self.rnd.below(100);
        if self.r.lives.len() < 3 && self.rnd.one_in(3) {
            n = 0;
        }
        if v.status != 0 && !self.rnd.one_in(4) {
            n = 75 + self.rnd.below(15);
        }
        match n {
            0..=9 => {
                let mut at = at;
                if self.r.lives.contains_key(&at) && !self.rnd.one_in(5) {
                    at = Spot { user: self.rnd.who(), exch: self.rnd.who(), id: self.rnd.below(IDS) };
                }
                let delay = self.rnd.of(&[0, 59, 60, 60, 60, 61, 600, 600, DAY, LONGEST, LONGEST + 1, u64::MAX]);
                Op::Open { at, delay, amount: self.deposit(), signed, elsewhere: self.rnd.one_in(25) }
            }
            10..=19 => {
                let by = if at.exch < PEOPLE && !self.rnd.one_in(6) { at.exch } else { by };
                Op::Fund { by, at, amount: self.deposit(), signed }
            }
            20..=29 => self.split(true),
            30..=55 => self.split(false),
            56..=64 => Op::Exit { by, at, signed },
            65..=74 => Op::Finalize { at },
            75..=83 => Op::Pay { at, to, purse, account },
            84..=89 => Op::Remove { at, to: if self.rnd.one_in(8) { to } else { at.user }, purse, account: if self.rnd.one_in(8) { account } else { at.user } },
            90..=94 => {
                let what = if USD { self.rnd.below(3) as u8 } else { 0 };
                Op::Gift { at, amount: 2_000_000 + self.rnd.below(3_000_000), what }
            }
            _ => {
                let last = if USD { 9 } else { 7 };
                let step = self.rnd.below(256) as u8;
                let mut data = vec![step];
                // A length no step has.
                let extra = self.rnd.of(&[1usize, 2, 7, 9, 15, 17, 55, 57, 300]);
                data.extend((0..extra).map(|_| self.rnd.next() as u8));
                if step > last && self.rnd.one_in(2) {
                    data.truncate(1);
                }
                if self.rnd.one_in(20) {
                    data.clear();
                }
                Op::Junk { at, data }
            }
        }
    }

    /// How long to wait: often right to the end of something, or a second less.
    fn wait(&mut self) -> u64 {
        let at = self.spot();
        if let Some(v) = self.r.lives.get(&at) {
            let end = if v.status != 0 { v.ended + v.delay } else if v.exit != 0 { v.exit + v.delay } else { 0 };
            if end > self.r.now && self.rnd.one_in(2) {
                return end - self.r.now - self.rnd.below(2);
            }
        }
        self.rnd.of(&[0, 0, 1, 30, 59, 60, 600, 3600, DAY - 1, DAY])
    }

    /// A few steps as one transaction. With an honest side: nothing it would
    /// have to sign and hasn't.
    fn theirs(&mut self) -> Vec<Op> {
        let n = self.rnd.of(&[1, 1, 1, 2, 3]);
        let mut ops = vec![];
        for _ in 0..n {
            let o = self.op();
            let bad = match &o {
                Op::Open { at, .. } => at.user == 0,
                Op::Fund { by, .. } | Op::Exit { by, .. } => *by == 0,
                Op::Split { shown: s, .. } => (s.by.0 == 0 || s.by.1 == 0) && !self.signed.iter().any(|m| Shown { by: s.by, bent: s.bent, ..*m } == *s),
                Op::Junk { at, .. } => at.user == 0,
                _ => false,
            };
            if !(self.honest && bad) {
                ops.push(o);
            }
        }
        ops
    }

    fn play(&mut self, moves: usize) -> Result<(), String> {
        for i in 0..moves {
            if self.rnd.one_in(5) {
                let secs = self.wait();
                if self.honest {
                    self.watch(self.r.now + secs)?;
                }
                self.pass(secs);
            }
            if self.honest && self.rnd.one_in(2) {
                self.my_turn()?;
            }
            let ops = self.theirs();
            if !ops.is_empty() {
                self.send(&ops)?;
            }
            if i % 50 == 49 {
                self.everything()?;
            }
        }
        self.empty()
    }

    fn must(&mut self, ops: &[Op]) -> Result<(), String> {
        if self.send(ops)? {
            return Ok(());
        }
        Err(format!("stuck: {ops:?} isn't allowed"))
    }

    /// Every vault that's left, emptied the way one side can alone.
    fn empty(&mut self) -> Result<(), String> {
        for at in self.r.lives.keys().copied().collect::<Vec<_>>() {
            let by = if at.exch == 0 || self.rnd.one_in(2) { at.exch } else { at.user };
            if self.r.lives[&at].status == 0 {
                if self.r.lives[&at].exit == 0 {
                    self.must(&[Op::Exit { by, at, signed: true }])?;
                }
                let v = self.r.lives[&at];
                let end = (v.exit + v.delay).max(self.r.now);
                if self.honest {
                    self.watch(end)?;
                }
                self.pass(end - self.r.now);
                self.must(&[Op::Finalize { at }])?;
            }
            for (side, to) in [(1, at.user), (2, at.exch)] {
                if self.r.lives[&at].paid & side == 0 {
                    self.must(&[Op::Pay { at, to, purse: at, account: to }])?;
                }
            }
            let v = self.r.lives[&at];
            let end = (v.ended + v.delay).max(self.r.now);
            if self.honest {
                self.watch(end)?;
            }
            self.pass(end - self.r.now);
            self.must(&[Op::Remove { at, to: at.user, purse: at, account: at.user }])?;
        }
        self.everything()
    }

    // ------------------------------------------------------- the honest side

    fn sign(&mut self, at: Spot, settle: bool, nonce: u64, amount: u64) {
        let opened = self.r.lives[&at].opened;
        self.signed.push(Shown { settle, at, opened, nonce, amount, by: (at.user, at.exch), bent: 0 });
    }

    fn my_turn(&mut self) -> Result<(), String> {
        let own: Vec<(Spot, Life)> = self.r.lives.iter().filter(|(at, _)| at.user == 0 || at.exch == 0).map(|(a, v)| (*a, *v)).collect();
        if own.len() < 2 || self.rnd.one_in(12) {
            let at = Spot { user: 0, exch: 1 + self.rnd.below(PEOPLE as u64 - 1) as usize, id: self.rnd.below(IDS) };
            if !self.r.lives.contains_key(&at) {
                let (delay, amount) = (self.rnd.of(&[60, 600, DAY]), 1 + self.rnd.below(50 * SOL));
                return self.must(&[Op::Open { at, delay, amount, signed: true, elsewhere: false }]);
            }
        }
        if own.is_empty() {
            return Ok(());
        }
        let (at, v) = own[self.rnd.below(own.len() as u64) as usize];
        if v.status != 0 {
            return Ok(());
        }
        let n = self.rnd.below(20);
        let m = self.mine.entry((at, v.opened)).or_default();
        match n {
            // One it hasn't got back yet: it signs nothing more until it has.
            0..=11 if m.maybe.is_some() => {
                if n < 4 && v.exit == 0 {
                    m.have.extend(m.maybe.take());
                }
            }
            0..=11 if v.exit == 0 && !m.done => {
                m.next += 1;
                let nonce = m.next;
                let amount = self.rnd.next() % (v.amount + 1); // (never more than the vault holds now)
                let m = self.mine.get_mut(&(at, v.opened)).unwrap();
                if n < 3 {
                    m.maybe = Some((nonce, amount)); // the other side keeps its own signature back
                } else {
                    m.have.push((nonce, amount));
                }
                self.sign(at, false, nonce, amount);
            }
            12 | 13 if v.exit == 0 && !m.done && at.exch == 0 => {
                let amount = 1 + self.rnd.below(20 * SOL);
                self.must(&[Op::Fund { by: 0, at, amount, signed: true }])?;
            }
            14 if v.exit == 0 && !m.done && m.maybe.is_none() => {
                m.done = true;
                let (nonce, amount) = m.have.last().copied().unwrap_or((0, v.user_put));
                self.sign(at, true, nonce, amount);
            }
            15 if v.exit == 0 => self.must(&[Op::Exit { by: 0, at, signed: true }])?,
            16..=17 => self.look(at)?,
            _ => {}
        }
        Ok(())
    }

    /// Its watchtower, for one vault: the newest state goes in.
    fn look(&mut self, at: Spot) -> Result<(), String> {
        let v = self.r.lives[&at];
        if v.status != 0 || v.exit == 0 || self.r.now >= v.exit + v.delay {
            return Ok(());
        }
        let Some((nonce, amount)) = self.mine.get(&(at, v.opened)).and_then(|m| m.have.last().copied()) else {
            return Ok(());
        };
        if v.has_state && v.nonce >= nonce {
            return Ok(());
        }
        let shown = Shown { settle: false, at, opened: v.opened, nonce, amount, by: (at.user, at.exch), bent: 0 };
        self.must(&[Op::Split { settle: false, at, nonce, amount, shown }])
    }

    /// It looks at least once in every window, before the clock gets to `until`.
    fn watch(&mut self, until: u64) -> Result<(), String> {
        for at in self.r.lives.keys().copied().collect::<Vec<_>>() {
            let v = self.r.lives[&at];
            if (at.user == 0 || at.exch == 0) && v.status == 0 && v.exit != 0 && until >= v.exit + v.delay {
                self.look(at)?;
            }
        }
        Ok(())
    }

    /// Its vaults that ended, ended with its newest state (or with one it
    /// signed later and never got back).
    fn ended_well(&mut self) -> Result<(), String> {
        for (at, v) in &self.r.lives {
            if at.user != 0 && at.exch != 0 || v.status == 0 {
                continue;
            }
            let m = self.mine.entry((*at, v.opened)).or_default();
            if m.checked {
                continue;
            }
            m.checked = true;
            let newest = m.have.last().map(|s| s.1).unwrap_or(v.user_put);
            if v.user_amount != newest && Some(v.user_amount) != m.maybe.map(|s| s.1) {
                return Err(format!("{at:?} ended with {} for the user; its newest state says {newest}, maybe {:?}", v.user_amount, m.maybe));
            }
        }
        Ok(())
    }
}

fn hammer(honest: bool) {
    let long = std::env::var("CASTLEKEEP_HAMMER").ok().map(|s| s.parse().expect("CASTLEKEEP_HAMMER is a number of seconds"));
    let threads = if long.is_some() { std::thread::available_parallelism().map_or(4, |n| n.get().saturating_sub(2).max(1)) } else { 4 };
    let end = Instant::now() + Duration::from_secs(long.unwrap_or(5));
    let first = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).unwrap().as_nanos() as u64;
    let (games, tries, done) = (AtomicU64::new(0), AtomicU64::new(0), AtomicU64::new(0));
    let (stop, wrong) = (AtomicBool::new(false), Mutex::new(None));
    std::thread::scope(|s| {
        for t in 0..threads as u64 {
            let (games, tries, done, stop, wrong) = (&games, &tries, &done, &stop, &wrong);
            s.spawn(move || {
                let base = fresh();
                let mut n = 0;
                while Instant::now() < end && !stop.load(Relaxed) {
                    let seed = first.wrapping_add(t << 40).wrapping_add(n);
                    n += 1;
                    let mut g = Game::new(&base, seed, honest);
                    if let Err(e) = g.play(200) {
                        stop.store(true, Relaxed);
                        let from = g.story.len().saturating_sub(25);
                        wrong.lock().unwrap().get_or_insert(format!("seed {seed}: {e}\nthe moves before it:\n  {}", g.story[from..].join("\n  ")));
                    }
                    games.fetch_add(1, Relaxed);
                    tries.fetch_add(g.tries, Relaxed);
                    done.fetch_add(g.done, Relaxed);
                }
            });
        }
    });
    if let Some(e) = wrong.lock().unwrap().take() {
        panic!("after {} transactions, {e}", tries.load(Relaxed));
    }
    let (games, tries, done) = (games.load(Relaxed), tries.load(Relaxed), done.load(Relaxed));
    println!("{games} games, {tries} transactions, {done} of them allowed");
    assert!(games > 0 && done > tries / 20, "hardly anything happened");
}

#[test]
fn rules() {
    hammer(false);
}

#[test]
fn one_honest_side() {
    hammer(true);
}
