//! The vault program's rules, tried on a simulated Solana (litesvm).
//! Build the programs first: see solana/README.md.

use castlevault::{No, VAULT_LEN, VAULT_SEED};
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
const DAY: u64 = 86_400;
const SYSTEM: Address = Address::new_from_array([0; 32]);
const ED25519: Address = Address::from_str_const("Ed25519SigVerify111111111111111111111111111");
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
    svm.add_program(program, &built("castlevault")).unwrap();
    svm.add_program(anything, &built("accepts_anything")).unwrap();
    let mut n = Net { svm, program, anything, user: Keypair::new(), exch: Keypair::new(), other: Keypair::new() };
    for who in [n.user.pubkey(), n.exch.pubkey(), n.other.pubkey()] {
        n.svm.airdrop(&who, 1000 * SOL).unwrap();
    }
    n.pass(10);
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
    fn has(&self, a: &Address) -> u64 {
        self.svm.get_balance(a).unwrap_or(0)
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
                AccountMeta::new_readonly(SYSTEM, false),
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
                AccountMeta::new(who, true),
                AccountMeta::new(vault, false),
                AccountMeta::new_readonly(SYSTEM, false),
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
        self.ix(vec![6], vec![AccountMeta::new(vault, false), AccountMeta::new(to, false)])
    }
    fn remove(&self, vault: Address, to: Address) -> Instruction {
        self.ix(vec![7], vec![AccountMeta::new(vault, false), AccountMeta::new(to, false)])
    }
}

#[test]
fn a_whole_life() {
    let mut n = net();
    let (u, x) = (n.user.pubkey(), n.exch.pubkey());
    let v = n.at(1);
    let deposit = n.svm.minimum_balance_for_rent_exemption(VAULT_LEN);

    n.ok("open with 5", &[n.open(1, DAY, 5 * SOL)]);
    n.ok("fund (exchange adds 3)", &[n.fund(v, 3 * SOL)]);
    n.ok("fund again (1 more)", &[n.fund(v, SOL)]);
    let k = n.kept(&v);
    assert_eq!((k.amount, k.user_deposit, k.exchange_deposit), (9 * SOL, 5 * SOL, 4 * SOL));
    assert_eq!(n.has(&v), 9 * SOL + deposit);
    assert_eq!(n.has(&u), 995 * SOL - deposit);

    n.no("finalize without an exit", &[n.finalize(v)], No::NoExit);
    n.no("a state without an exit", &n.submit(v, 1, SOL), No::NoExit);
    n.no("pay while it's open", &[n.pay(v, u)], No::NotEnded);
    n.no("remove while it's open", &[n.remove(v, u)], No::NotEnded);

    n.pass(100);
    n.ok("request an exit", &[n.exit(v)]);
    n.no("a second exit", &[n.exit(v)], No::ExitRunning);
    n.no("adding coins during an exit", &[n.fund(v, SOL)], No::ExitRunning);
    n.no("settling during an exit", &n.settle(v, 3, SOL), No::ExitRunning);
    n.ok("submit state 1", &n.submit(v, 1, 2 * SOL));
    n.no("state 1 again", &n.submit(v, 1, 2 * SOL), No::NewerState);
    n.no("state 0", &n.submit(v, 0, 9 * SOL), No::NewerState);
    n.no("more than the vault has", &n.submit(v, 9, 9 * SOL + 1), No::SplitTooLarge);
    n.ok("submit state 2", &n.submit(v, 2, 6 * SOL));
    n.no("finalize at once", &[n.finalize(v)], No::WindowRunning);
    n.pass(DAY - 1);
    n.no("finalize a second early", &[n.finalize(v)], No::WindowRunning);
    n.pass(1);
    n.no("a state after the window", &n.submit(v, 3, 0), No::WindowEnded);
    n.ok("finalize, and pay both", &[n.finalize(v), n.pay(v, u), n.pay(v, x)]);
    assert_eq!(n.has(&u), 1001 * SOL - deposit);
    assert_eq!(n.has(&x), 999 * SOL);
    assert_eq!(n.kept(&v).status, 2);

    n.no("finalize again", &[n.finalize(v)], No::Ended);
    n.no("pay the user again", &[n.pay(v, u)], No::AlreadyPaid);
    n.no("pay the exchange again", &[n.pay(v, x)], No::AlreadyPaid);
    n.no("exit again", &[n.exit(v)], No::Ended);
    n.no("remove at once", &[n.remove(v, u)], No::TooSoon);
    n.pass(DAY);
    n.no("remove, deposit to somebody else", &[n.remove(v, n.other.pubkey())], No::WrongAddress);
    n.ok("remove", &[n.remove(v, u)]);
    assert_eq!(n.has(&u), 1001 * SOL);
    assert_eq!(n.has(&v), 0);
    n.no("remove twice", &[n.remove(v, u)], No::NoVault);
}

#[test]
fn settling_needs_its_own_signatures() {
    let mut n = net();
    let (u, x) = (n.user.pubkey(), n.exch.pubkey());
    let v = n.at(1);
    n.ok("open", &[n.open(1, DAY, 5 * SOL)]);
    n.no("settle in the opening slot", &n.settle(v, 1, SOL), No::TooSoon);
    n.pass(1);

    let state = n.submit(v, 1, SOL)[0].clone();
    n.no("with the signatures of a state", &[state, n.split_ix(true, v, 1, SOL)], No::BadSignatures);
    let good = n.settle(v, 1, 2 * SOL);
    n.no("another split", &[good[0].clone(), n.split_ix(true, v, 1, 3 * SOL)], No::BadSignatures);
    n.no("another number", &[good[0].clone(), n.split_ix(true, v, 2, 2 * SOL)], No::BadSignatures);
    n.no("more than it holds", &n.settle(v, 1, 5 * SOL + 1), No::SplitTooLarge);
    n.ok("settle, and pay both", &[good.clone(), vec![n.pay(v, x), n.pay(v, u)]].concat());
    assert_eq!(n.has(&x), 1003 * SOL);
    n.no("settle twice", &good, No::Ended);
    n.no("adding coins to it", &[n.fund(v, SOL)], No::Ended);

    // The other way round: a settle signature is no state.
    let v = n.at(2);
    n.ok("open another", &[n.open(2, DAY, 5 * SOL)]);
    n.ok("exit", &[n.exit(v)]);
    let settle = n.settle(v, 1, SOL)[0].clone();
    n.no("a state with settle signatures", &[settle, n.split_ix(false, v, 1, SOL)], No::BadSignatures);
}

#[test]
fn with_no_state_deposits_go_back() {
    let mut n = net();
    let (u, x) = (n.user.pubkey(), n.exch.pubkey());
    let v = n.at(1);
    let before = (n.has(&u), n.has(&x));
    n.ok("open, exchange adds, exit", &[n.open(1, 60, 5 * SOL), n.fund(v, 2 * SOL), n.exit_by(x, v)]);
    n.pass(60);
    n.ok("finalize, and pay both", &[n.finalize(v), n.pay(v, x), n.pay(v, u)]);
    n.pass(60);
    n.ok("remove", &[n.remove(v, u)]);
    assert_eq!((n.has(&u), n.has(&x)), before);
}

/// Every way we could think of to pass a signature check without the signatures.
#[test]
fn faked_signature_checks() {
    let mut n = net();
    let (u, x) = (n.user.pubkey(), n.exch.pubkey());
    let v = n.at(1);
    n.ok("open", &[n.open(1, DAY, 5 * SOL)]);
    n.ok("exit", &[n.exit(v)]);
    let msg = n.msg(false, &v, 1, 0);
    let step = n.split_ix(false, v, 1, 0);
    let real = checked([u, x], [sign(&n.user, &msg), sign(&n.exch, &msg)], &msg);
    let bad = No::BadSignatures;

    n.no("no check at all", &[step.clone()], bad);
    n.no("the check comes after", &[step.clone(), ed(real.clone())], bad);
    let between = n.ix(vec![9], vec![]);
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
    n.ok("open two in one go", &[n.open(1, 60, 5 * SOL), n.open(2, 60, 5 * SOL)]);
    n.ok("exit from both", &[n.exit(a), n.exit(b)]);
    let for_a = n.submit(a, 7, SOL)[0].clone();
    n.no("one's state at the other", &[for_a, n.split_ix(false, b, 7, SOL)], No::BadSignatures);

    // The same number again, after the first was removed: nothing signed for
    // the first one works on the second.
    let (old_state, old_settle) = (n.submit(a, 7, SOL)[0].clone(), n.settle(a, 8, SOL)[0].clone());
    n.pass(60);
    n.ok("finalize, pay", &[n.finalize(a), n.pay(a, u), n.pay(a, n.exch.pubkey())]);
    n.pass(60);
    n.ok("remove", &[n.remove(a, u)]);
    n.pass(1);
    n.ok("open number 1 again", &[n.open(1, 60, 5 * SOL)]);
    n.pass(1);
    n.no("the first one's settlement", &[old_settle, n.split_ix(true, a, 8, SOL)], No::BadSignatures);
    n.ok("exit", &[n.exit(a)]);
    n.no("the first one's state", &[old_state, n.split_ix(false, a, 7, SOL)], No::BadSignatures);
    n.ok("a new state", &n.submit(a, 1, SOL));
}

/// What one side does to its own address can't keep the other side's money.
#[test]
fn neither_side_can_block_the_other() {
    let mut n = net();
    let (u, x) = (n.user.pubkey(), n.exch.pubkey());
    let v = n.at(1);
    n.ok("open, exit", &[n.open(1, 60, 5 * SOL), n.exit(v)]);
    n.ok("a state with crumbs for the exchange", &n.submit(v, 1, 5 * SOL - 1000));
    // The exchange empties its address: Solana refuses to leave 1000 lamports there.
    n.svm.set_account(x, Account::default()).unwrap();
    n.pass(60);
    n.refused("paying both at once", &[n.finalize(v), n.pay(v, u), n.pay(v, x)]);
    let had = n.has(&u);
    n.ok("the user alone", &[n.finalize(v), n.pay(v, u)]);
    assert_eq!(n.has(&u), had + 5 * SOL - 1000);
    n.pass(60);
    n.no("remove with the exchange unpaid", &[n.remove(v, u)], No::NotPaidYet);
    n.svm.airdrop(&x, SOL).unwrap();
    n.ok("the exchange, once it can be paid", &[n.pay(v, x), n.remove(v, u)]);
    assert_eq!(n.has(&x), SOL + 1000);
}

#[test]
fn who_may_do_what() {
    let mut n = net();
    let (u, x, o) = (n.user.pubkey(), n.exch.pubkey(), n.other.pubkey());
    let v = n.at(1);
    n.no("nothing locked", &[n.open(1, DAY, 0)], No::NothingLocked);
    n.no("too short a window", &[n.open(1, 59, SOL)], No::DelayTooShort);
    n.no("too long a window", &[n.open(1, 31 * DAY, SOL)], No::DelayTooLong);
    n.no("the user as the exchange", &[n.open_at(n.at_with(1, &u), u, 1, DAY, SOL)], No::BadExchange);
    n.no("no exchange", &[n.open_at(n.at_with(1, &SYSTEM), SYSTEM, 1, DAY, SOL)], No::BadExchange);
    n.no("another vault's address", &[n.open_at(n.at(2), x, 1, DAY, SOL)], No::WrongAddress);
    n.refused("more than the user has", &[n.open(1, DAY, 5000 * SOL)]);
    n.refused("more than there is", &[n.open(1, DAY, u64::MAX)]);
    let mut unsigned = n.open(1, DAY, SOL);
    unsigned.accounts[0].is_signer = false;
    n.no("without the user's signature", &[unsigned], No::MustSign);

    // Somebody sent a little SOL to the address first, to get in the way.
    n.svm.airdrop(&v, 890_880).unwrap();
    n.ok("open anyway", &[n.open(1, DAY, 5 * SOL)]);
    n.no("open it again", &[n.open(1, DAY, 5 * SOL)], No::AlreadyOpen);

    n.no("a stranger adds coins", &[n.fund_by(o, v, SOL)], No::NotTheExchange);
    n.no("the user adds coins", &[n.fund_by(u, v, SOL)], No::NotTheExchange);
    n.no("the exchange adds nothing", &[n.fund(v, 0)], No::NothingLocked);
    n.refused("the exchange adds more than there is", &[n.fund(v, u64::MAX)]);
    let mut unsigned = n.fund(v, SOL);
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
    for d in [vec![], vec![8], vec![255; 40], vec![2], vec![4, 1, 2], vec![0; 57], vec![5, 0], vec![6, 1]] {
        n.refused("nonsense", &[n.ix(d, two.clone())]);
    }
    for step in 0..8 {
        n.refused("no accounts", &[n.ix(vec![step; 1], vec![])]);
    }

    n.ok("exit", &[n.exit(v)]);
    n.pass(DAY);
    n.ok("finalize", &[n.finalize(v)]);
    n.no("pay a stranger", &[n.pay(v, o)], No::NotAParty);
    n.refused("pay the vault itself", &[n.pay(v, v)]);
    let mut locked = n.pay(v, u);
    locked.accounts[1].is_writable = false;
    // (the fee payer is a stranger, so the user's account really is read-only)
    n.refused("pay an account that can't be written", &[locked]);
    n.ok("pay", &[n.pay(v, u), n.pay(v, x)]);
}

/// Random steps in a random order, against a few lines that say what should
/// happen. No SOL may ever appear, vanish or go to the wrong side.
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
            n.svm.airdrop(&who, 1000 * SOL).unwrap();
        }
        let (u, x) = (n.user.pubkey(), n.exch.pubkey());
        let v = n.at(round);
        let deposit = n.svm.minimum_balance_for_rent_exemption(VAULT_LEN);
        let mine = 1 + rnd(50) * SOL;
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
                    let add = rnd(5) * SOL;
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
            let user = 1000 * SOL - mine - if gone { 0 } else { deposit } + if paid_u { share } else { 0 };
            let exch = 1000 * SOL - theirs + if paid_x { total - share } else { 0 };
            assert_eq!((n.has(&u), n.has(&x)), (user, exch), "seed {seed}, round {round}, step {step}");
            assert_eq!(n.has(&u) + n.has(&x) + n.has(&v), 2000 * SOL);
            n.pass(rnd(90));
        }
    }
    println!("{done} steps, {went} of them allowed");
    assert!(went > 600);
}
