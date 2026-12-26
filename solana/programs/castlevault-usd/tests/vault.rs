//! The dollar vault program's rules, tried on a simulated Solana (litesvm) with
//! Solana's real token programs. Mostly castlevault's own tests, with dollars.
//! Build the programs first: see solana/README.md.

use castlevault_usd::{No, DECIMALS, DOLLAR_SEED, MOST, PURSE_SEED, VAULT_LEN, VAULT_SEED};
use litesvm::{types::TransactionMetadata, LiteSVM};
use solana_account::Account;
use solana_address::Address;
use solana_clock::Clock;
use solana_instruction::{AccountMeta, Instruction};
use solana_instruction_error::InstructionError;
use solana_keypair::Keypair;
use solana_message::Message;
use solana_signer::Signer;
use solana_transaction::Transaction;
use solana_transaction_error::TransactionError;

const SOL: u64 = 1_000_000_000;
const USD: u64 = 100_000_000;
const PURSE_LEN: usize = 165;
const DAY: u64 = 86_400;
const SYSTEM: Address = Address::new_from_array([0; 32]);
const ED25519: Address = Address::from_str_const("Ed25519SigVerify111111111111111111111111111");
const TOKEN: Address = Address::from_str_const("TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA");
const ASSOCIATED: Address = Address::from_str_const("ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL");
const LIST: Address = Address::from_str_const("Sysvar1nstructions1111111111111111111111111");

struct Net {
    svm: LiteSVM,
    program: Address,
    anything: Address,
    user: Keypair,
    exch: Keypair,
    other: Keypair, // a stranger, who also pays every fee
}

fn built(name: &str) -> Vec<u8> {
    let dir = std::env::var("CARGO_TARGET_DIR").unwrap_or_else(|_| "../../target".into());
    std::fs::read(format!("{dir}/deploy/{name}.so")).expect("build the programs first (cargo-build-sbf)")
}

fn net() -> Net {
    let mut svm = LiteSVM::new();
    let program = Address::new_from_array([7; 32]);
    let anything = Address::new_from_array([8; 32]);
    svm.add_program(program, &built("castlevault_usd")).unwrap();
    svm.add_program(anything, &built("accepts_anything")).unwrap();
    let mut n = Net { svm, program, anything, user: Keypair::new(), exch: Keypair::new(), other: Keypair::new() };
    for who in [n.user.pubkey(), n.exch.pubkey(), n.other.pubkey()] {
        n.svm.airdrop(&who, 1000 * SOL).unwrap();
    }
    n.pass(10);
    n.ok("make the dollar", &[n.make()]);
    for who in [n.user.pubkey(), n.exch.pubkey(), n.other.pubkey()] {
        n.send(&[n.create(who), n.minted(n.dollars(&who), 1000 * USD)]).unwrap();
    }
    n
}

/// The Ed25519 call the wallets send: both keys, both signatures, one message.
fn checked(keys: [Address; 2], sigs: [[u8; 64]; 2], msg: &[u8]) -> Vec<u8> {
    let mut d = vec![2u8, 0];
    for i in 0..2u16 {
        for f in [94 + i * 64, u16::MAX, 30 + i * 32, u16::MAX, 222, msg.len() as u16, u16::MAX] {
            d.extend(f.to_le_bytes());
        }
    }
    keys.iter().for_each(|k| d.extend(k.as_ref()));
    sigs.iter().for_each(|s| d.extend(s));
    d.extend(msg);
    d
}

fn ed(data: Vec<u8>) -> Instruction {
    Instruction { program_id: ED25519, accounts: vec![], data }
}

fn sign(k: &Keypair, msg: &[u8]) -> [u8; 64] {
    k.sign_message(msg).as_ref().try_into().unwrap()
}

#[derive(Debug, PartialEq)]
struct Kept {
    opened: u64,
    amount: u64,
    user_deposit: u64,
    exchange_deposit: u64,
    exit_start: u64,
    nonce: u64,
    user_amount: u64,
    has_state: bool,
    status: u8,
    paid: u8,
}

impl Net {
    fn clock(&self) -> Clock {
        self.svm.get_sysvar::<Clock>()
    }
    /// Time goes by (and slots with it).
    fn pass(&mut self, secs: u64) {
        let mut c = self.clock();
        c.unix_timestamp = c.unix_timestamp.max(1_700_000_000) + secs as i64;
        c.slot += 1 + secs * 2;
        self.svm.set_sysvar(&c);
        self.svm.expire_blockhash();
    }
    fn at(&self, id: u64) -> Address {
        self.at_with(id, &self.exch.pubkey())
    }
    fn at_with(&self, id: u64, exch: &Address) -> Address {
        Address::find_program_address(
            &[VAULT_SEED, self.user.pubkey().as_ref(), exch.as_ref(), &id.to_le_bytes()],
            &self.program,
        )
        .0
    }
    fn sol(&self, a: &Address) -> u64 {
        self.svm.get_balance(a).unwrap_or(0)
    }
    /// The dollars in somebody's usual token account.
    fn has(&self, who: &Address) -> u64 {
        self.held(&self.dollars(who))
    }
    fn held(&self, account: &Address) -> u64 {
        match self.svm.get_account(account) {
            Some(a) if a.data.len() == PURSE_LEN => u64::from_le_bytes(a.data[64..72].try_into().unwrap()),
            _ => 0,
        }
    }
    fn mint(&self) -> Address {
        Address::find_program_address(&[DOLLAR_SEED], &self.program).0
    }
    fn dollars(&self, who: &Address) -> Address {
        Address::find_program_address(&[who.as_ref(), TOKEN.as_ref(), self.mint().as_ref()], &ASSOCIATED).0
    }
    fn purse(&self, vault: &Address) -> Address {
        Address::find_program_address(&[PURSE_SEED, vault.as_ref()], &self.program).0
    }
    fn make(&self) -> Instruction {
        self.ix(
            vec![8],
            vec![
                AccountMeta::new(self.other.pubkey(), true),
                AccountMeta::new(self.mint(), false),
                AccountMeta::new_readonly(SYSTEM, false),
                AccountMeta::new_readonly(TOKEN, false),
            ],
        )
    }
    /// Anybody can make somebody's usual token account, and pays for it.
    fn create(&self, who: Address) -> Instruction {
        let accounts = vec![
            AccountMeta::new(self.other.pubkey(), true),
            AccountMeta::new(self.dollars(&who), false),
            AccountMeta::new_readonly(who, false),
            AccountMeta::new_readonly(self.mint(), false),
            AccountMeta::new_readonly(SYSTEM, false),
            AccountMeta::new_readonly(TOKEN, false),
        ];
        Instruction { program_id: ASSOCIATED, accounts, data: vec![1] }
    }
    fn minted(&self, to: Address, amount: u64) -> Instruction {
        let mut d = vec![9u8];
        d.extend(amount.to_le_bytes());
        let accounts = vec![
            AccountMeta::new(self.mint(), false),
            AccountMeta::new(to, false),
            AccountMeta::new_readonly(TOKEN, false),
        ];
        self.ix(d, accounts)
    }
    /// The token program's own step: who owns `from` sends some of it.
    fn sent(&self, by: Address, from: Address, to: Address, amount: u64) -> Instruction {
        let mut d = vec![3u8];
        d.extend(amount.to_le_bytes());
        let accounts =
            vec![AccountMeta::new(from, false), AccountMeta::new(to, false), AccountMeta::new_readonly(by, true)];
        Instruction { program_id: TOKEN, accounts, data: d }
    }
    fn kept(&self, vault: &Address) -> Kept {
        let d = self.svm.get_account(vault).expect("a vault").data;
        let n = |at: usize| u64::from_le_bytes(d[at..at + 8].try_into().unwrap());
        Kept {
            opened: n(80),
            amount: n(88),
            user_deposit: n(96),
            exchange_deposit: n(104),
            exit_start: n(120),
            nonce: n(136),
            user_amount: n(144),
            has_state: d[152] == 1,
            status: d[153],
            paid: d[154],
        }
    }
    fn send(&mut self, ixs: &[Instruction]) -> Result<TransactionMetadata, TransactionError> {
        self.svm.expire_blockhash();
        let msg = Message::new(ixs, Some(&self.other.pubkey()));
        let mut keys = vec![&self.other];
        for k in [&self.user, &self.exch] {
            if ixs.iter().any(|i| i.accounts.iter().any(|a| a.is_signer && a.pubkey == k.pubkey())) {
                keys.push(k);
            }
        }
        let tx = Transaction::new(&keys, msg, self.svm.latest_blockhash());
        self.svm.send_transaction(tx).map_err(|f| f.err)
    }
    fn ok(&mut self, what: &str, ixs: &[Instruction]) {
        match self.send(ixs) {
            Ok(m) => println!("{what:<34} {:>6} units", m.compute_units_consumed),
            Err(e) => panic!("{what}: {e:?}"),
        }
    }
    fn no(&mut self, what: &str, ixs: &[Instruction], why: No) {
        match self.send(ixs) {
            Err(TransactionError::InstructionError(_, InstructionError::Custom(n))) if n == why as u32 => {}
            r => panic!("{what}: wanted {why:?}, got {:?}", r.map(|_| "it went through")),
        }
    }
    fn refused(&mut self, what: &str, ixs: &[Instruction]) -> TransactionError {
        self.send(ixs).map(|_| ()).expect_err(what)
    }

    fn ix(&self, data: Vec<u8>, accounts: Vec<AccountMeta>) -> Instruction {
        Instruction { program_id: self.program, accounts, data }
    }
    fn open_at(&self, vault: Address, exch: Address, id: u64, delay: u64, amount: u64) -> Instruction {
        let mut d = vec![0u8];
        d.extend(exch.as_ref());
        [id, delay, amount].iter().for_each(|n| d.extend(n.to_le_bytes()));
        self.ix(
            d,
            vec![
                AccountMeta::new(self.user.pubkey(), true),
                AccountMeta::new(vault, false),
                AccountMeta::new(self.purse(&vault), false),
                AccountMeta::new(self.dollars(&self.user.pubkey()), false),
                AccountMeta::new_readonly(self.mint(), false),
                AccountMeta::new_readonly(SYSTEM, false),
                AccountMeta::new_readonly(TOKEN, false),
            ],
        )
    }
    fn open(&self, id: u64, delay: u64, amount: u64) -> Instruction {
        self.open_at(self.at(id), self.exch.pubkey(), id, delay, amount)
    }
    fn fund_by(&self, who: Address, vault: Address, amount: u64) -> Instruction {
        let mut d = vec![1u8];
        d.extend(amount.to_le_bytes());
        self.ix(
            d,
            vec![
                AccountMeta::new_readonly(who, true),
                AccountMeta::new(vault, false),
                AccountMeta::new(self.purse(&vault), false),
                AccountMeta::new(self.dollars(&who), false),
                AccountMeta::new_readonly(TOKEN, false),
            ],
        )
    }
    fn fund(&self, vault: Address, amount: u64) -> Instruction {
        self.fund_by(self.exch.pubkey(), vault, amount)
    }
    fn msg(&self, settle: bool, vault: &Address, nonce: u64, user: u64) -> Vec<u8> {
        let mut m = if settle { b"castlekeep-settle".to_vec() } else { b"castlekeep-state".to_vec() };
        m.extend(vault.as_ref());
        [self.kept(vault).opened, nonce, user].iter().for_each(|n| m.extend(n.to_le_bytes()));
        m
    }
    fn split_ix(&self, settle: bool, vault: Address, nonce: u64, user: u64) -> Instruction {
        let mut d = vec![if settle { 2u8 } else { 4 }];
        [nonce, user].iter().for_each(|n| d.extend(n.to_le_bytes()));
        self.ix(d, vec![AccountMeta::new(vault, false), AccountMeta::new_readonly(LIST, false)])
    }
    fn both(&self, msg: &[u8]) -> Instruction {
        ed(checked(
            [self.user.pubkey(), self.exch.pubkey()],
            [sign(&self.user, msg), sign(&self.exch, msg)],
            msg,
        ))
    }
    fn settle(&self, vault: Address, nonce: u64, user: u64) -> Vec<Instruction> {
        vec![self.both(&self.msg(true, &vault, nonce, user)), self.split_ix(true, vault, nonce, user)]
    }
    fn submit(&self, vault: Address, nonce: u64, user: u64) -> Vec<Instruction> {
        vec![self.both(&self.msg(false, &vault, nonce, user)), self.split_ix(false, vault, nonce, user)]
    }
    fn exit_by(&self, who: Address, vault: Address) -> Instruction {
        self.ix(vec![3], vec![AccountMeta::new_readonly(who, true), AccountMeta::new(vault, false)])
    }
    fn exit(&self, vault: Address) -> Instruction {
        self.exit_by(self.user.pubkey(), vault)
    }
    fn finalize(&self, vault: Address) -> Instruction {
        self.ix(vec![5], vec![AccountMeta::new(vault, false)])
    }
    fn pay(&self, vault: Address, to: Address) -> Instruction {
        self.ix(vec![6], self.out(vault, AccountMeta::new_readonly(to, false)))
    }
    fn remove(&self, vault: Address, to: Address) -> Instruction {
        self.ix(vec![7], self.out(vault, AccountMeta::new(to, false)))
    }
    fn out(&self, vault: Address, to: AccountMeta) -> Vec<AccountMeta> {
        let account = self.dollars(&to.pubkey);
        vec![
            AccountMeta::new(vault, false),
            to,
            AccountMeta::new(self.purse(&vault), false),
            AccountMeta::new(account, false),
            AccountMeta::new_readonly(TOKEN, false),
        ]
    }
}

#[test]
fn a_whole_life() {
    let mut n = net();
    let (u, x) = (n.user.pubkey(), n.exch.pubkey());
    let v = n.at(1);
    let deposit = n.svm.minimum_balance_for_rent_exemption(VAULT_LEN) + n.svm.minimum_balance_for_rent_exemption(PURSE_LEN);
    let sol = n.sol(&u);

    n.ok("open with 5", &[n.open(1, DAY, 5 * USD)]);
    n.ok("fund (exchange adds 3)", &[n.fund(v, 3 * USD)]);
    n.ok("fund again (1 more)", &[n.fund(v, USD)]);
    let k = n.kept(&v);
    assert_eq!((k.amount, k.user_deposit, k.exchange_deposit), (9 * USD, 5 * USD, 4 * USD));
    assert_eq!(n.held(&n.purse(&v)), 9 * USD);
    assert_eq!((n.has(&u), n.has(&x)), (995 * USD, 996 * USD));
    assert_eq!(n.sol(&u), sol - deposit);

    n.no("finalize without an exit", &[n.finalize(v)], No::NoExit);
    n.no("a state without an exit", &n.submit(v, 1, USD), No::NoExit);
    n.no("pay while it's open", &[n.pay(v, u)], No::NotEnded);
    n.no("remove while it's open", &[n.remove(v, u)], No::NotEnded);

    n.pass(100);
    n.ok("request an exit", &[n.exit(v)]);
    n.no("a second exit", &[n.exit(v)], No::ExitRunning);
    n.no("adding coins during an exit", &[n.fund(v, USD)], No::ExitRunning);
    n.no("settling during an exit", &n.settle(v, 3, USD), No::ExitRunning);
    n.ok("submit state 1", &n.submit(v, 1, 2 * USD));
    n.no("state 1 again", &n.submit(v, 1, 2 * USD), No::NewerState);
    n.no("state 0", &n.submit(v, 0, 9 * USD), No::NewerState);
    n.no("more than the vault has", &n.submit(v, 9, 9 * USD + 1), No::SplitTooLarge);
    n.ok("submit state 2", &n.submit(v, 2, 6 * USD));
    n.no("finalize at once", &[n.finalize(v)], No::WindowRunning);
    n.pass(DAY - 1);
    n.no("finalize a second early", &[n.finalize(v)], No::WindowRunning);
    n.pass(1);
    n.no("a state after the window", &n.submit(v, 3, 0), No::WindowEnded);
    n.ok("finalize, and pay both", &[n.finalize(v), n.pay(v, u), n.pay(v, x)]);
    assert_eq!(n.has(&u), 1001 * USD);
    assert_eq!(n.has(&x), 999 * USD);
    assert_eq!(n.kept(&v).status, 2);

    n.no("finalize again", &[n.finalize(v)], No::Ended);
    n.no("pay the user again", &[n.pay(v, u)], No::AlreadyPaid);
    n.no("pay the exchange again", &[n.pay(v, x)], No::AlreadyPaid);
    n.no("exit again", &[n.exit(v)], No::Ended);
    n.no("remove at once", &[n.remove(v, u)], No::TooSoon);
    n.pass(DAY);
    n.no("remove, deposit to somebody else", &[n.remove(v, n.other.pubkey())], No::WrongAddress);
    // Somebody sent it dollars and SOL by mistake: they go to the user too.
    let o = n.other.pubkey();
    n.ok("dollars sent to the purse", &[n.sent(o, n.dollars(&o), n.purse(&v), 7)]);
    n.svm.airdrop(&v, 1234).unwrap();
    n.ok("remove", &[n.remove(v, u)]);
    assert_eq!(n.has(&u), 1001 * USD + 7);
    assert_eq!((n.sol(&v), n.sol(&n.purse(&v))), (0, 0));
    assert_eq!(n.sol(&u), sol + 1234);
    n.no("remove twice", &[n.remove(v, u)], No::NoVault);
}

#[test]
fn settling_needs_its_own_signatures() {
    let mut n = net();
    let (u, x) = (n.user.pubkey(), n.exch.pubkey());
    let v = n.at(1);
    n.ok("open", &[n.open(1, DAY, 5 * USD)]);
    n.no("settle in the opening slot", &n.settle(v, 1, USD), No::TooSoon);
    n.pass(1);

    let state = n.submit(v, 1, USD)[0].clone();
    n.no("with the signatures of a state", &[state, n.split_ix(true, v, 1, USD)], No::BadSignatures);
    let good = n.settle(v, 1, 2 * USD);
    n.no("another split", &[good[0].clone(), n.split_ix(true, v, 1, 3 * USD)], No::BadSignatures);
    n.no("another number", &[good[0].clone(), n.split_ix(true, v, 2, 2 * USD)], No::BadSignatures);
    n.no("more than it holds", &n.settle(v, 1, 5 * USD + 1), No::SplitTooLarge);
    n.ok("settle, and pay both", &[good.clone(), vec![n.pay(v, x), n.pay(v, u)]].concat());
    assert_eq!(n.has(&x), 1003 * USD);
    n.no("settle twice", &good, No::Ended);
    n.no("adding coins to it", &[n.fund(v, USD)], No::Ended);

    // The other way round: a settle signature is no state.
    let v = n.at(2);
    n.ok("open another", &[n.open(2, DAY, 5 * USD)]);
    n.ok("exit", &[n.exit(v)]);
    let settle = n.settle(v, 1, USD)[0].clone();
    n.no("a state with settle signatures", &[settle, n.split_ix(false, v, 1, USD)], No::BadSignatures);
}

#[test]
fn with_no_state_deposits_go_back() {
    let mut n = net();
    let (u, x) = (n.user.pubkey(), n.exch.pubkey());
    let v = n.at(1);
    let before = (n.has(&u), n.has(&x), n.sol(&u));
    n.ok("open, exchange adds, exit", &[n.open(1, 60, 5 * USD), n.fund(v, 2 * USD), n.exit_by(x, v)]);
    n.pass(60);
    n.ok("finalize, and pay both", &[n.finalize(v), n.pay(v, x), n.pay(v, u)]);
    n.pass(60);
    n.ok("remove", &[n.remove(v, u)]);
    assert_eq!((n.has(&u), n.has(&x), n.sol(&u)), before);
}

/// A vault may start empty: the user buys the exchange's dollars into it.
#[test]
fn an_empty_vault() {
    let mut n = net();
    let (u, x) = (n.user.pubkey(), n.exch.pubkey());
    let v = n.at(1);
    let mut open = n.open(1, DAY, 0);
    open.accounts[3] = AccountMeta::new(n.dollars(&Address::new_unique()), false); // (no account needed for nothing)
    n.ok("open with nothing", &[open]);
    n.ok("the exchange adds 10", &[n.fund(v, 10 * USD)]);
    n.pass(1);
    n.ok("settle, all for the user", &[n.settle(v, 1, 10 * USD), vec![n.pay(v, u), n.pay(v, x)]].concat());
    assert_eq!((n.has(&u), n.has(&x)), (1010 * USD, 990 * USD));
}

/// The test dollar: made once, and then by anyone for anyone, some at a time.
#[test]
fn test_dollars() {
    let mut n = net();
    let o = n.other.pubkey();
    n.no("make it again", &[n.make()], No::AlreadyMade);
    let d = n.svm.get_account(&n.mint()).unwrap().data;
    assert_eq!((d[44], d[45], &d[46..50]), (DECIMALS, 1, &[0u8; 4][..])); // decimals, in use, nobody can freeze
    n.ok("the most at once", &[n.minted(n.dollars(&o), MOST)]);
    assert_eq!(n.has(&o), 1000 * USD + MOST);
    n.no("more than that", &[n.minted(n.dollars(&o), MOST + 1)], No::TooMuch);
    n.no("to an address without an account", &[n.minted(Address::new_unique(), 1)], No::NoDollarAccount);
    let mut other = n.minted(n.dollars(&o), 1);
    other.accounts[0].pubkey = Address::new_unique();
    n.no("another token", &[other], No::WrongAddress);
    // Only this program makes them: the token program refuses anybody else.
    let mut d = vec![7u8];
    d.extend(5u64.to_le_bytes());
    let accounts =
        vec![AccountMeta::new(n.mint(), false), AccountMeta::new(n.dollars(&o), false), AccountMeta::new_readonly(o, true)];
    n.refused("made by a stranger", &[Instruction { program_id: TOKEN, accounts, data: d }]);
}

/// Another token of the same kind isn't dollars, and other people's accounts
/// aren't the user's.
#[test]
fn only_the_right_accounts() {
    let mut n = net();
    let (u, x, o) = (n.user.pubkey(), n.exch.pubkey(), n.other.pubkey());
    let v = n.at(1);
    let change = |mut i: Instruction, at: usize, to: Address| {
        i.accounts[at].pubkey = to;
        i
    };
    // A token of the attacker's own: a copy of the user's account that says it has plenty of it.
    let fake_mint = Address::new_unique();
    let mut copy = n.svm.get_account(&n.dollars(&u)).unwrap();
    copy.data[..32].copy_from_slice(fake_mint.as_ref());
    let fake = Address::new_unique();
    n.svm.set_account(fake, copy).unwrap();
    n.no("open with another token", &[change(n.open(1, DAY, 5 * USD), 3, fake)], No::NoDollarAccount);
    n.no("another token as the dollar", &[change(n.open(1, DAY, 5 * USD), 4, fake_mint)], No::WrongAddress);
    n.no("open with somebody else's", &[change(n.open(1, DAY, 5 * USD), 3, n.dollars(&x))], No::NoDollarAccount);
    n.no("another purse", &[change(n.open(1, DAY, 5 * USD), 2, n.purse(&n.at(2)))], No::WrongAddress);
    n.no("more than the user has", &[n.open(1, DAY, 1000 * USD + 1)], No::NotEnough);
    // Somebody sent the purse's address a little SOL first, to get in the way.
    n.svm.airdrop(&n.purse(&v), 890_880).unwrap();
    n.ok("open", &[n.open(1, DAY, 5 * USD)]);
    n.ok("open another", &[n.open(2, DAY, 5 * USD)]);
    n.no("add to another's purse", &[change(n.fund(v, USD), 2, n.purse(&n.at(2)))], No::WrongAddress);
    n.no("add somebody else's", &[change(n.fund(v, USD), 3, n.dollars(&u))], No::NoDollarAccount);
    n.no("add more than there is", &[n.fund(v, 2000 * USD)], No::NotEnough);
    n.no("add it from itself", &[change(n.fund(v, USD), 3, n.purse(&v))], No::NoDollarAccount);
    n.pass(1);
    n.ok("settle", &n.settle(v, 1, 3 * USD));
    n.no("the user's part to a stranger", &[change(n.pay(v, u), 3, n.dollars(&o))], No::WrongAddress);
    n.no("from another purse", &[change(n.pay(v, u), 2, n.purse(&n.at(2)))], No::WrongAddress);
    // Another account of the user's: a wallet wouldn't look there.
    let second = Address::new_unique();
    let mut copy = n.svm.get_account(&n.dollars(&u)).unwrap();
    copy.data[64..72].fill(0);
    n.svm.set_account(second, copy).unwrap();
    n.no("to an account nobody looks at", &[change(n.pay(v, u), 3, second)], No::WrongAddress);
    // The user gave their usual account away: it isn't paid until it's theirs again.
    let was = n.svm.get_account(&n.dollars(&u)).unwrap();
    let mut given = was.clone();
    given.data[32..64].copy_from_slice(o.as_ref());
    n.svm.set_account(n.dollars(&u), given).unwrap();
    n.no("to an account given away", &[n.pay(v, u)], No::NoDollarAccount);
    n.ok("the exchange gets its part anyway", &[n.pay(v, x)]);
    n.svm.set_account(n.dollars(&u), was).unwrap();
    n.ok("and the user", &[n.pay(v, u)]);
    assert_eq!((n.has(&u), n.has(&x)), (993 * USD, 1002 * USD));
    // The vault's address can't be asked to sign for anything else.
    let sent = n.sent(v, n.purse(&n.at(2)), n.dollars(&o), USD);
    let mut unsigned = sent;
    unsigned.accounts[2].is_signer = false;
    n.refused("a stranger empties a purse", &[unsigned]);
}

/// Every way we could think of to pass a signature check without the signatures.
#[test]
fn faked_signature_checks() {
    let mut n = net();
    let (u, x) = (n.user.pubkey(), n.exch.pubkey());
    let v = n.at(1);
    n.ok("open", &[n.open(1, DAY, 5 * USD)]);
    n.ok("exit", &[n.exit(v)]);
    let msg = n.msg(false, &v, 1, 0);
    let step = n.split_ix(false, v, 1, 0);
    let real = checked([u, x], [sign(&n.user, &msg), sign(&n.exch, &msg)], &msg);
    let bad = No::BadSignatures;

    n.no("no check at all", &[step.clone()], bad);
    n.no("the check comes after", &[step.clone(), ed(real.clone())], bad);
    let between = n.ix(vec![10], vec![]);
    n.refused("a broken step in between", &[ed(real.clone()), between, step.clone()]);
    let gap = Instruction { program_id: n.anything, accounts: vec![], data: vec![] };
    n.no("not right before", &[ed(real.clone()), gap, step.clone()], bad);

    let yes = Instruction { program_id: n.anything, accounts: vec![], data: real.clone() };
    n.no("another program said yes", &[yes, step.clone()], bad);

    // The user signs for both sides, or signs with a key of their own.
    let me = Keypair::new();
    for (what, keys, sigs) in [
        ("both by the user", [u, u], [sign(&n.user, &msg), sign(&n.user, &msg)]),
        ("another key for the user", [me.pubkey(), x], [sign(&me, &msg), sign(&n.exch, &msg)]),
        ("another key for the exchange", [u, me.pubkey()], [sign(&n.user, &msg), sign(&me, &msg)]),
        ("the wrong way round", [x, u], [sign(&n.exch, &msg), sign(&n.user, &msg)]),
    ] {
        n.no(what, &[ed(checked(keys, sigs, &msg)), step.clone()], bad);
    }
    // A signature that's wrong: the network itself refuses.
    let e = n.refused(
        "a made-up signature",
        &[ed(checked([u, x], [sign(&n.user, &msg), sign(&me, &msg)], &msg)), step.clone()],
    );
    assert!(!matches!(e, TransactionError::InstructionError(1, _)), "it reached the vault: {e:?}");

    // The call checks nothing, or only one, but shows what's wanted.
    for count in [0u8, 1] {
        let mut d = real.clone();
        d[94 + 64..94 + 128].fill(0); // no signature from the exchange
        d[0] = count;
        let r = n.send(&[ed(d), step.clone()]);
        assert!(r.is_err(), "{count} signatures checked went through");
    }
    let mut d = checked([u, x], [sign(&n.user, &msg), [0; 64]], &msg);
    d[0] = 1;
    n.no("only the user's was checked", &[ed(d), step.clone()], bad);

    // The offsets point at another call, where the attacker's own keys are.
    let mine = checked([me.pubkey(); 2], [sign(&me, &msg); 2], &msg);
    let mut shown = checked([u, x], [[0; 64]; 2], &msg);
    for i in 0..2 {
        for f in [1, 3, 6] {
            let at = 2 + i * 14 + f * 2;
            shown[at..at + 2].copy_from_slice(&0u16.to_le_bytes());
        }
    }
    n.no("the offsets point elsewhere", &[ed(mine.clone()), ed(shown), step.clone()], bad);

    // The offsets point at other bytes of the same call.
    let mut d = checked([u, x], [[0; 64]; 2], &msg);
    let at = d.len() as u16;
    d.extend(me.pubkey().as_ref());
    d.extend(sign(&me, &msg));
    for i in 0..2usize {
        d[2 + i * 14..4 + i * 14].copy_from_slice(&(at + 32).to_le_bytes());
        d[6 + i * 14..8 + i * 14].copy_from_slice(&at.to_le_bytes());
    }
    n.no("extra bytes at the end", &[ed(d), step.clone()], bad);

    // A made-up list of instructions.
    let fake = Address::new_unique();
    let list = Account { lamports: SOL, data: vec![0; 400], owner: n.other.pubkey(), executable: false, rent_epoch: 0 };
    n.svm.set_account(fake, list).unwrap();
    let mut s = step.clone();
    s.accounts[1].pubkey = fake;
    n.refused("a made-up instruction list", &[ed(real.clone()), s]);

    assert!(!n.kept(&v).has_state);
    n.ok("the real one", &[ed(real), step]);
}

#[test]
fn signatures_belong_to_one_vault() {
    let mut n = net();
    let u = n.user.pubkey();
    let (a, b) = (n.at(1), n.at(2));
    n.ok("open two in one go", &[n.open(1, 60, 5 * USD), n.open(2, 60, 5 * USD)]);
    n.ok("exit from both", &[n.exit(a), n.exit(b)]);
    let for_a = n.submit(a, 7, USD)[0].clone();
    n.no("one's state at the other", &[for_a, n.split_ix(false, b, 7, USD)], No::BadSignatures);

    // The same number again, after the first was removed: nothing signed for
    // the first one works on the second.
    let (old_state, old_settle) = (n.submit(a, 7, USD)[0].clone(), n.settle(a, 8, USD)[0].clone());
    n.pass(60);
    n.ok("finalize, pay", &[n.finalize(a), n.pay(a, u), n.pay(a, n.exch.pubkey())]);
    n.pass(60);
    n.ok("remove", &[n.remove(a, u)]);
    n.pass(1);
    n.ok("open number 1 again", &[n.open(1, 60, 5 * USD)]);
    n.pass(1);
    n.no("the first one's settlement", &[old_settle, n.split_ix(true, a, 8, USD)], No::BadSignatures);
    n.ok("exit", &[n.exit(a)]);
    n.no("the first one's state", &[old_state, n.split_ix(false, a, 7, USD)], No::BadSignatures);
    n.ok("a new state", &n.submit(a, 1, USD));
}

/// What one side does to its own account can't keep the other side's money.
#[test]
fn neither_side_can_block_the_other() {
    let mut n = net();
    let (u, x) = (n.user.pubkey(), n.exch.pubkey());
    let v = n.at(1);
    n.ok("open, exit", &[n.open(1, 60, 5 * USD), n.exit(v)]);
    n.ok("a state with a little for the exchange", &n.submit(v, 1, 4 * USD));
    // The exchange has no token account (any more).
    n.svm.set_account(n.dollars(&x), Account::default()).unwrap();
    n.pass(60);
    n.no("paying both at once", &[n.finalize(v), n.pay(v, u), n.pay(v, x)], No::NoDollarAccount);
    n.ok("the user alone", &[n.finalize(v), n.pay(v, u)]);
    assert_eq!(n.has(&u), 999 * USD);
    n.pass(60);
    n.no("remove with the exchange unpaid", &[n.remove(v, u)], No::NotPaidYet);
    n.ok("anybody makes its account, and it's paid", &[n.create(x), n.pay(v, x), n.remove(v, u)]);
    assert_eq!(n.has(&x), USD);

    // A side that gets nothing needs no account.
    let v = n.at(2);
    n.ok("open another", &[n.open(2, 60, 5 * USD)]);
    n.pass(1);
    n.svm.set_account(n.dollars(&x), Account::default()).unwrap();
    n.ok("settle, all for the user", &[n.settle(v, 1, 5 * USD), vec![n.pay(v, x), n.pay(v, u)]].concat());
    n.pass(60);
    n.ok("remove", &[n.remove(v, u)]);
    assert_eq!(n.has(&u), 999 * USD);
}

#[test]
fn who_may_do_what() {
    let mut n = net();
    let (u, x, o) = (n.user.pubkey(), n.exch.pubkey(), n.other.pubkey());
    let v = n.at(1);
    n.no("too short a window", &[n.open(1, 59, USD)], No::DelayTooShort);
    n.no("too long a window", &[n.open(1, 31 * DAY, USD)], No::DelayTooLong);
    n.no("the user as the exchange", &[n.open_at(n.at_with(1, &u), u, 1, DAY, USD)], No::BadExchange);
    n.no("no exchange", &[n.open_at(n.at_with(1, &SYSTEM), SYSTEM, 1, DAY, USD)], No::BadExchange);
    n.no("another vault's address", &[n.open_at(n.at(2), x, 1, DAY, USD)], No::WrongAddress);
    n.no("more than the user has", &[n.open(1, DAY, 5000 * USD)], No::NotEnough);
    n.no("more than there is", &[n.open(1, DAY, u64::MAX)], No::NotEnough);
    let mut unsigned = n.open(1, DAY, USD);
    unsigned.accounts[0].is_signer = false;
    n.no("without the user's signature", &[unsigned], No::MustSign);

    // Somebody sent a little USD to the address first, to get in the way.
    n.svm.airdrop(&v, 890_880).unwrap();
    n.ok("open anyway", &[n.open(1, DAY, 5 * USD)]);
    n.no("open it again", &[n.open(1, DAY, 5 * USD)], No::AlreadyOpen);

    n.no("a stranger adds coins", &[n.fund_by(o, v, USD)], No::NotTheExchange);
    n.no("the user adds coins", &[n.fund_by(u, v, USD)], No::NotTheExchange);
    n.no("the exchange adds nothing", &[n.fund(v, 0)], No::NothingLocked);
    n.refused("the exchange adds more than there is", &[n.fund(v, u64::MAX)]);
    let mut unsigned = n.fund(v, USD);
    unsigned.accounts[0].is_signer = false;
    n.no("without its signature", &[unsigned], No::MustSign);
    n.no("a stranger asks for an exit", &[n.exit_by(o, v)], No::NotAParty);
    let mut unsigned = n.exit(v);
    unsigned.accounts[0].is_signer = false;
    n.no("an exit nobody signed", &[unsigned], No::MustSign);

    // Accounts that aren't vaults, one of them with a real vault's contents.
    n.no("a wallet as a vault", &[n.exit(o)], No::NoVault);
    let fake = Address::new_unique();
    let mut copy = n.svm.get_account(&v).unwrap();
    copy.owner = n.anything;
    n.svm.set_account(fake, copy.clone()).unwrap();
    n.no("a copy another program made", &[n.exit(fake)], No::NoVault);
    copy.owner = n.program;
    copy.data = vec![0; VAULT_LEN];
    n.svm.set_account(fake, copy).unwrap();
    n.no("an empty account given to the program", &[n.exit(fake)], No::NoVault);

    // Messages that make no sense.
    let two = vec![AccountMeta::new(v, false), AccountMeta::new_readonly(LIST, false)];
    for d in [vec![], vec![10], vec![255; 40], vec![2], vec![4, 1, 2], vec![0; 57], vec![5, 0], vec![6, 1]] {
        n.refused("nonsense", &[n.ix(d, two.clone())]);
    }
    for step in 0..10 {
        n.refused("no accounts", &[n.ix(vec![step; 1], vec![])]);
    }

    n.ok("exit", &[n.exit(v)]);
    n.pass(DAY);
    n.ok("finalize", &[n.finalize(v)]);
    n.no("pay a stranger", &[n.pay(v, o)], No::NotAParty);
    n.refused("pay the vault itself", &[n.pay(v, v)]);
    let mut locked = n.pay(v, u);
    locked.accounts[3].is_writable = false;
    n.refused("pay an account that can't be written", &[locked]);
    n.ok("pay", &[n.pay(v, u), n.pay(v, x)]);
}

/// Random steps in a random order, against a few lines that say what should
/// happen. No dollar may ever appear, vanish or go to the wrong side.
#[test]
fn random_steps() {
    let seed: u64 = std::env::var("SEED").ok().and_then(|s| s.parse().ok()).unwrap_or(20261224);
    let mut r = seed;
    let mut rnd = move |n: u64| {
        r ^= r << 13;
        r ^= r >> 7;
        r ^= r << 17;
        r % n
    };
    let (mut done, mut went) = (0, 0);
    let mut n = net();
    for round in 0..300u64 {
        // (one network for all rounds: starting one is the slow part)
        (n.user, n.exch) = (Keypair::new(), Keypair::new());
        for who in [n.user.pubkey(), n.exch.pubkey()] {
            n.svm.airdrop(&who, SOL).unwrap();
            n.send(&[n.create(who), n.minted(n.dollars(&who), 1000 * USD)]).unwrap();
        }
        let (u, x) = (n.user.pubkey(), n.exch.pubkey());
        let v = n.at(round);
        let deposit = n.svm.minimum_balance_for_rent_exemption(VAULT_LEN) + n.svm.minimum_balance_for_rent_exemption(PURSE_LEN);
        let mine = rnd(2) + rnd(50) * USD;
        let delay = 60 + rnd(200);
        n.send(&[n.open(round, delay, mine)]).unwrap();
        let (mut theirs, mut exit, mut best) = (0u64, None::<u64>, None::<(u64, u64)>);
        let mut end = None::<(u64, u64)>; // the user's share, and when
        let (mut paid_u, mut paid_x, mut gone) = (false, false, false);
        let opened = n.kept(&v).opened;
        for _ in 0..25 {
            let now = n.clock().unix_timestamp as u64;
            let total = mine + theirs;
            let running = end.is_none() && exit.map_or(false, |e| now < e + delay);
            let nonce = rnd(12);
            let share = rnd(total + total / 10 + 1);
            let (ixs, want) = match rnd(9) {
                0 => {
                    let add = rnd(5) * USD;
                    (vec![n.fund(v, add)], !gone && add > 0 && end.is_none() && exit.is_none())
                }
                1 if !gone => (
                    n.settle(v, nonce, share),
                    end.is_none() && exit.is_none() && share <= total && n.clock().slot > opened,
                ),
                2 => (vec![n.exit(v)], !gone && end.is_none() && exit.is_none()),
                3 | 4 if !gone => (
                    n.submit(v, nonce, share),
                    running && share <= total && best.map_or(true, |b| nonce > b.0),
                ),
                5 => (vec![n.finalize(v)], end.is_none() && exit.map_or(false, |e| now >= e + delay)),
                6 => (vec![n.pay(v, u)], !gone && end.is_some() && !paid_u),
                7 => (vec![n.pay(v, x)], !gone && end.is_some() && !paid_x),
                8 => (
                    vec![n.remove(v, u)],
                    !gone && paid_u && paid_x && end.map_or(false, |e| now >= e.1 + delay),
                ),
                _ => continue,
            };
            let step = ixs.last().unwrap().data[0];
            let got = n.send(&ixs);
            assert_eq!(got.is_ok(), want, "seed {seed}, round {round}, step {step}: {:?}", got.err());
            done += 1;
            if want {
                went += 1;
                match step {
                    1 => theirs += u64::from_le_bytes(ixs[0].data[1..9].try_into().unwrap()),
                    2 => end = Some((share, now)),
                    3 => exit = Some(now),
                    4 => best = Some((nonce, share)),
                    5 => end = Some((best.map_or(mine, |b| b.1), now)),
                    6 if ixs[0].accounts[1].pubkey == u => paid_u = true,
                    6 => paid_x = true,
                    _ => gone = true,
                }
            }
            let share = end.map_or(0, |e| e.0);
            let total = mine + theirs;
            let user = 1000 * USD - mine + if paid_u { share } else { 0 };
            let exch = 1000 * USD - theirs + if paid_x { total - share } else { 0 };
            assert_eq!((n.has(&u), n.has(&x)), (user, exch), "seed {seed}, round {round}, step {step}");
            assert_eq!(n.has(&u) + n.has(&x) + n.held(&n.purse(&v)), 2000 * USD);
            assert_eq!(n.sol(&u), SOL - if gone { 0 } else { deposit });
            n.pass(rnd(90));
        }
    }
    println!("{done} steps, {went} of them allowed");
    assert!(went > 600);
}
