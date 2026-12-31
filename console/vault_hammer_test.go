//go:build !js

package main

// Hammering the Ethereum vault contracts: random moves by anyone, with every
// signature that exists (old ones, other vaults', damaged ones), at any time,
// from ordinary addresses and from ones with code that refuses coins or calls
// the vault back in the middle of a payment.
//
//   - TestHammerRules: hamModel is the rules written down a second time, apart
//     from the contracts. After every move the contract and the rules have to
//     agree about what was allowed and where every coin is; the coins have to
//     add up; and at the end every vault can still be emptied.
//   - TestHammerHonest: one side keeps to what the programs do (its newest
//     state goes in during an exit window), the other does anything at all.
//     The honest side always ends with its newest state's share.
//   - TestHammerCatches: the contracts with a mistake put in on purpose, which
//     the two above have to find (needs Hardhat's compiler).
//   - TestHammerMachine: the small machine (vault_hammer_evm_test.go) says
//     what Hardhat says.
//
// They run a few seconds; CASTLEKEEP_HAMMER=10m makes the first two run that
// long on every processor (TESTING.md). Test networks only: this looks for
// mistakes, it doesn't prove there are none.

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"castlekeep-console/demo"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"

	"github.com/btcsuite/btcd/btcec/v2"
	secpecdsa "github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// hamKind is one of the three contracts.
type hamKind struct {
	name, file string
	bin        string
	pq, usd    bool
}

func hamKinds() []hamKind {
	return []hamKind{
		{name: "Ethereum", file: "CastleVault2", bin: nodes.CastleVaultBin},
		{name: "Quantum", file: "CastleVaultPQ2", bin: nodes.CastleVaultPQBin, pq: true},
		{name: "Dollars", file: "CastleVaultUSD", bin: nodes.CastleVaultUSDBin, usd: true},
	}
}

const (
	hamPeople = 6             // ordinary addresses, except the last two, which can have code
	hamCoded  = hamPeople - 2 // the first of those
	hamVaultA = hamPeople     // the vault contract itself
	hamNobody = hamPeople + 1 // the zero address
	hamAll    = hamPeople + 2
)

// What an address with code does when it's paid.
const (
	hamTakes = iota
	hamRefuses
	hamBreaks
	hamCallsBack
)

type hamSig struct {
	who    int
	what   byte // 's' a state, 't' a settlement, 'e' an exit, 'p' a permit
	id     uint64
	nonce  uint64
	amount u256
	until  uint64 // a permit's
	bad    bool   // damaged afterwards
	raw    []byte // v, r, s as three words, or a one-time signature
}

// hamOp is one move.
type hamOp struct {
	what   string
	from   int
	to     int
	id     uint64
	nonce  uint64
	amount u256
	value  u256 // coins sent along
	delay  uint64
	us, es hamSig
	exch   bool
	data   []byte
}

func (o hamOp) String() string {
	s := fmt.Sprintf("%d: %s", o.from, o.what)
	switch o.what {
	case "open":
		s += fmt.Sprintf(" with %d, window %d, %v (permit %s)", o.to, o.delay, o.amount.big(), o.us)
	case "settle", "submit":
		s += fmt.Sprintf(" #%d state %d share %v [%s] [%s]", o.id, o.nonce, o.amount.big(), o.us, o.es)
	case "wait":
		s += fmt.Sprintf(" %d s", o.delay)
	case "exit", "finalize":
		s += fmt.Sprintf(" #%d", o.id)
	default:
		s += fmt.Sprintf(" #%d to %d, %v", o.id, o.to, o.amount.big())
	}
	if !o.value.zero() {
		s += fmt.Sprintf(" sending %v", o.value.big())
	}
	return s
}

func (s hamSig) String() string {
	if s.raw == nil {
		return "none"
	}
	bad := ""
	if s.bad {
		bad = " damaged"
	}
	return fmt.Sprintf("%d signed %c #%d %d %v%s", s.who, s.what, s.id, s.nonce, s.amount.big(), bad)
}

// ------------------------------------------------------------------ the rules

type hamVault struct {
	user, exch      int
	total, ud, ed   u256
	delay, exitFrom uint64
	best            uint64
	bestUser        u256
	hasBest, closed bool
}

type hamModel struct {
	kind   hamKind
	first  uint64
	now    uint64
	vaults []hamVault
	coins  [hamAll]u256 // ETH everyone has (the contract's too)
	owed   [hamAll]u256
	usd    [hamAll]u256
	allow  [hamAll]u256 // what the vault contract may take of someone's dollars
	permit [hamAll]uint64
	code   [hamAll]int
	back   [hamAll]hamOp
	busy   [hamAll]bool
}

func (m *hamModel) copy() hamModel {
	c := *m
	c.vaults = append([]hamVault(nil), m.vaults...)
	return c
}

// do is a move by the rules: whether it's allowed, and what it changes.
func (m *hamModel) do(o hamOp) bool {
	was := m.copy()
	if m.try(o) {
		return true
	}
	*m = was
	return false
}

func (m *hamModel) signed(s hamSig, who int, what byte, o hamOp) bool {
	return s.raw != nil && !s.bad && s.who == who && s.what == what && s.id == o.id && (what == 'e' || s.nonce == o.nonce && s.amount == o.amount)
}

func (m *hamModel) try(o hamOp) bool {
	if m.coins[o.from].less(o.value) {
		return false
	}
	m.coins[o.from] = m.coins[o.from].sub(o.value)
	at := hamVaultA
	if o.what == "transfer" { // (coins straight to someone)
		at = o.to
	}
	m.coins[at] = m.coins[at].add(o.value)
	paying := o.what == "open" && !m.kind.usd || o.what == "fund" && !m.kind.usd
	if !paying && !o.value.zero() {
		return false
	}
	var v *hamVault
	if o.id >= m.first && o.id-m.first < uint64(len(m.vaults)) {
		v = &m.vaults[o.id-m.first]
	}
	switch o.what {
	case "open":
		amount := o.value
		if m.kind.usd {
			amount = o.amount
		} else if amount.zero() {
			return false
		}
		if o.to == hamNobody || o.to == o.from || o.delay < 60 {
			return false
		}
		if m.kind.usd && !amount.zero() {
			if m.allow[o.from].less(amount) && !m.permitted(o, amount) {
				return false
			}
			if !m.take(o.from, amount) {
				return false
			}
		}
		m.vaults = append(m.vaults, hamVault{user: o.from, exch: o.to, total: amount, ud: amount, delay: o.delay})
		return true
	case "fund":
		amount := o.value
		if m.kind.usd {
			amount = o.amount
		}
		if v == nil || o.from != v.exch || amount.zero() || v.closed || v.exitFrom != 0 {
			return false
		}
		if m.kind.usd && !m.take(o.from, amount) {
			return false
		}
		v.ed, v.total = v.ed.add(amount), v.total.add(amount)
		return true
	case "settle":
		if v == nil || v.closed || v.exitFrom != 0 || v.total.less(o.amount) || !m.signed(o.us, v.user, 't', o) || !m.signed(o.es, v.exch, 't', o) {
			return false
		}
		m.payOut(o.id-m.first, o.amount)
		return true
	case "exit":
		if v == nil || v.closed || v.exitFrom != 0 {
			return false
		}
		if m.kind.pq {
			who := v.user
			if o.exch {
				who = v.exch
			}
			if !m.signed(o.us, who, 'e', o) {
				return false
			}
		} else if o.from != v.user && o.from != v.exch {
			return false
		}
		// A window that ends after the clock does can't be started. (Only who
		// opens a vault could ask for one; the programs use a day or less.)
		if v.delay > ^uint64(0)-m.now {
			return false
		}
		v.exitFrom = m.now
		return true
	case "submit":
		if v == nil || v.closed || v.exitFrom == 0 || m.now >= v.exitFrom+v.delay || v.hasBest && o.nonce <= v.best ||
			v.total.less(o.amount) || !m.signed(o.us, v.user, 's', o) || !m.signed(o.es, v.exch, 's', o) {
			return false
		}
		v.best, v.bestUser, v.hasBest = o.nonce, o.amount, true
		return true
	case "finalize":
		if v == nil || v.closed || v.exitFrom == 0 || m.now < v.exitFrom+v.delay {
			return false
		}
		share := v.ud
		if v.hasBest {
			share = v.bestUser
		}
		m.payOut(o.id-m.first, share)
		return true
	case "withdraw":
		n := m.owed[o.from]
		if n.zero() || m.kind.usd {
			return false
		}
		m.owed[o.from] = u256{}
		return m.pay(o.to, n)
	case "approve":
		m.allow[o.from] = o.amount
		return true
	case "permit":
		p := o.us
		if p.raw == nil || p.bad || p.what != 'p' || p.who != o.to || p.amount != o.amount || p.nonce != m.permit[o.to] || p.until != o.delay || m.now > p.until {
			return false
		}
		m.permit[o.to]++
		m.allow[o.to] = o.amount
		return true
	case "give": // dollars to someone
		return o.to != hamNobody && m.moveUSD(o.from, o.to, o.amount)
	case "steal", "junk": // someone else's dollars, or a call that isn't there
		return false
	case "wait":
		m.now += o.delay
		return true
	}
	panic(o.what)
}

func (m *hamModel) permitted(o hamOp, amount u256) bool {
	p := o.us
	if p.raw == nil || p.bad || p.what != 'p' || p.who != o.from || p.amount != amount || p.nonce != m.permit[o.from] || p.until != o.nonce || m.now > p.until {
		return false
	}
	m.permit[o.from]++
	m.allow[o.from] = amount
	return true
}

func (m *hamModel) moveUSD(from, to int, n u256) bool {
	if m.usd[from].less(n) {
		return false
	}
	m.usd[from] = m.usd[from].sub(n)
	m.usd[to] = m.usd[to].add(n)
	return true
}

func (m *hamModel) take(from int, n u256) bool {
	if m.allow[from].less(n) {
		return false
	}
	if m.allow[from] != wordBig(topWord) {
		m.allow[from] = m.allow[from].sub(n)
	}
	return m.moveUSD(from, hamVaultA, n)
}

func (m *hamModel) payOut(i uint64, share u256) {
	v := m.vaults[i]
	m.vaults[i].closed = true
	for _, p := range []struct {
		to int
		n  u256
	}{{v.user, share}, {v.exch, v.total.sub(share)}} {
		if p.n.zero() {
			continue
		}
		if m.kind.usd {
			m.moveUSD(hamVaultA, p.to, p.n)
		} else if !m.pay(p.to, p.n) {
			m.owed[p.to] = m.owed[p.to].add(p.n)
		}
	}
}

// pay sends coins out of the contract. An address with code may refuse them,
// or make a move of its own before this one is over.
func (m *hamModel) pay(to int, n u256) bool {
	if to == hamVaultA || m.code[to] == hamRefuses || m.code[to] == hamBreaks {
		return false
	}
	m.coins[hamVaultA] = m.coins[hamVaultA].sub(n)
	m.coins[to] = m.coins[to].add(n)
	if m.code[to] == hamCallsBack && !m.busy[to] {
		m.busy[to] = true
		m.do(m.back[to])
		m.busy[to] = false
	}
	return true
}

// ------------------------------------------------------------------ the contract

type hamWorld struct {
	kind  hamKind
	rnd   *rand.Rand
	m     *evm
	r     hamModel
	vault addr20
	token addr20
	who   [hamAll]addr20
	sigs  []hamSig
	known map[u256]hamKnown // signatures the stand-in signer made, by r
	real  func(who int, hash []byte) []byte
	log   []hamNote
	moves *atomic.Int64
	done  *atomic.Int64 // of those, allowed ones
}

// hamNote is a line of what happened, written out only when it's needed.
type hamNote struct {
	op   hamOp
	does int // -1: the move was made; else what the address now does when it's paid
}

func (w *hamWorld) story(last int) string {
	var out []string
	for _, n := range w.log[max(0, len(w.log)-last):] {
		s := n.op.String()
		if n.does >= 0 {
			s = fmt.Sprintf("address %d now does %d: %s", n.op.to, n.does, s)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n  ")
}

type hamKnown struct {
	hash [32]byte
	s    u256
	v    uint64
	a    addr20
}

// The quantum contract's books take a while to make: every test shares a few.
var hamBooks = sync.OnceValue(func() (out [hamAll]*rules.PQBook) {
	var wg sync.WaitGroup
	for i := range out {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = rules.PQBookFrom(nodes.Keccak([]byte("hammer"), []byte{byte(i)}), 0)
			out[i].Key()
		}()
	}
	wg.Wait()
	return out
})

func unhex(s string) []byte {
	b, err := hex.DecodeString(strings.TrimPrefix(strings.TrimSpace(s), "0x"))
	if err != nil {
		panic(err)
	}
	return b
}

func newHamWorld(kind hamKind, seed int64) *hamWorld {
	w := &hamWorld{kind: kind, rnd: rand.New(rand.NewSource(seed)), m: newEVM(), known: map[u256]hamKnown{}, moves: new(atomic.Int64), done: new(atomic.Int64)}
	for i := 0; i < hamPeople; i++ {
		copy(w.who[i][:], nodes.Keccak([]byte("hammer person"), []byte{byte(i)}))
	}
	w.m.recover = w.recover
	out, err := w.m.tx(w.who[0], nil, u256{}, unhex(kind.bin))
	if err != nil {
		panic("the contract can't be put up: " + err.Error())
	}
	copy(w.vault[:], out)
	w.who[hamVaultA] = w.vault
	w.r = hamModel{kind: kind, now: w.m.now}
	w.r.first, _ = wordOf(w.ask(w.vault, "nextId()")).small()
	for i := 0; i < hamPeople; i++ {
		w.setCoins(i, wordBig(new(big.Int).Lsh(big.NewInt(1), 90)))
	}
	if kind.usd {
		w.token = wordOf(w.ask(w.vault, "token()")).addr()
		for i := 0; i < hamPeople; i++ {
			n := wordBig(new(big.Int).Mul(big.NewInt(1e9), big.NewInt(1e18)))
			if _, err := w.m.tx(w.who[i], &w.token, u256{}, hamCall("mint(address,uint256)", w.who[i].word(), n)); err != nil {
				panic(err)
			}
			w.r.usd[i] = n
		}
	}
	return w
}

func (w *hamWorld) setCoins(i int, n u256) {
	w.m.at(w.who[i]).balance = n
	w.r.coins[i] = n
}

func hamCall(sig string, words ...u256) []byte {
	b := append([]byte(nil), hamSelector(sig)...)
	for _, x := range words {
		y := x.bytes()
		b = append(b, y[:]...)
	}
	return b
}

var hamSelectors sync.Map

func hamSelector(sig string) []byte {
	if b, ok := hamSelectors.Load(sig); ok {
		return b.([]byte)
	}
	b := nodes.Selector(sig)
	hamSelectors.Store(sig, b)
	return b
}

func (w *hamWorld) ask(at addr20, sig string, words ...u256) []byte {
	out, err := w.m.tx(w.who[hamNobody], &at, u256{}, hamCall(sig, words...))
	if err != nil {
		panic(sig + ": " + err.Error())
	}
	return out
}

// sign makes a signature on what s says.
func (w *hamWorld) sign(s hamSig) hamSig {
	var msg []byte
	chain, at := num(w.m.chainID).bytes(), w.vault
	id, amount := num(s.id).bytes(), s.amount.bytes()
	nonce := binary.BigEndian.AppendUint64(nil, s.nonce)
	switch s.what {
	case 's':
		msg = nodes.Keccak([]byte("castlekeep-state"), chain[:], at[:], id[:], nonce, amount[:])
	case 't':
		msg = nodes.Keccak([]byte("castlekeep-settle"), chain[:], at[:], id[:], nonce, amount[:])
	case 'e':
		msg = nodes.Keccak([]byte("castlekeep-exit"), chain[:], at[:], id[:])
	case 'p':
		name, one := nodes.Keccak([]byte("Castlekeep Test Dollar")), nodes.Keccak([]byte("1"))
		tok, me, it := w.token.word().bytes(), w.who[s.who].word().bytes(), at.word().bytes()
		n, until := num(s.nonce).bytes(), num(s.until).bytes()
		dom := nodes.Keccak(nodes.Keccak([]byte("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)")), name, one, chain[:], tok[:])
		what := nodes.Keccak(nodes.Keccak([]byte("Permit(address owner,address spender,uint256 value,uint256 nonce,uint256 deadline)")), me[:], it[:], amount[:], n[:], until[:])
		msg = nodes.Keccak([]byte("\x19\x01"), dom, what)
	}
	if w.kind.pq {
		s.raw = hamBooks()[s.who].SignPage(w.rnd.Intn(rules.PQPages), msg)
	} else {
		if s.what != 'p' {
			msg = nodes.Keccak([]byte("\x19Ethereum Signed Message:\n32"), msg)
		}
		if w.real != nil && s.who >= hamPeople { // (nobody has the contract's key)
			s.who, s.bad = 0, true
		}
		s.raw = w.ecdsa(s.who, msg)
	}
	w.sigs = append(w.sigs, s)
	return s
}

// ecdsa stands in for a signature: a random r and s that only recover knows
// (the real thing is slow; TestHammerMachine uses it).
func (w *hamWorld) ecdsa(who int, hash []byte) []byte {
	if w.real != nil {
		return w.real(who, hash)
	}
	k := hamKnown{a: w.who[who], v: 27 + uint64(w.rnd.Intn(2))}
	copy(k.hash[:], hash)
	r := u256{w.rnd.Uint64(), w.rnd.Uint64(), w.rnd.Uint64(), w.rnd.Uint64()}
	k.s = u256{w.rnd.Uint64(), w.rnd.Uint64(), w.rnd.Uint64(), w.rnd.Uint64()}
	w.known[r] = k
	v, a, b := num(k.v).bytes(), r.bytes(), k.s.bytes()
	return joined(v[:], a[:], b[:])
}

// recover is ecrecover for those: a wrong one gives nobody, or a stranger.
func (w *hamWorld) recover(hash [32]byte, v, r, s u256) (addr20, bool) {
	k, ok := w.known[r]
	if ok && k.hash == hash && k.s == s && v == num(k.v) {
		return k.a, true
	}
	if n, ok := v.small(); !ok || n != 27 && n != 28 || hash[0]&1 == 1 {
		return addr20{}, false
	}
	h := nodes.Keccak(hash[:], []byte{byte(v[0])})
	return wordOf(h).addr(), true
}

func realRecover(hash [32]byte, v, r, s u256) (addr20, bool) {
	n, ok := v.small()
	if !ok || n != 27 && n != 28 {
		return addr20{}, false
	}
	a, b := r.bytes(), s.bytes()
	pk, _, err := secpecdsa.RecoverCompact(joined([]byte{byte(n)}, a[:], b[:]), hash[:])
	if err != nil {
		return addr20{}, false
	}
	return wordOf(nodes.Keccak(pk.SerializeUncompressed()[1:])[12:]).addr(), true
}

// calldata is what a move sends.
func (w *hamWorld) calldata(o hamOp) []byte {
	id, amount := num(o.id), o.amount
	three := func(s hamSig) []byte {
		if s.raw == nil {
			return make([]byte, 96)
		}
		return s.raw
	}
	switch o.what {
	case "open":
		to, delay := w.who[o.to].word(), num(o.delay)
		if w.kind.usd {
			return append(hamCall("open(address,uint64,uint256,uint256,(uint8,bytes32,bytes32))", to, delay, amount, num(o.nonce)), three(o.us)...)
		}
		if w.kind.pq {
			return hamCall("open(address,uint64,bytes32,bytes32)", to, delay, wordOf(hamBooks()[o.from].Key()), wordOf(hamBooks()[o.to].Key()))
		}
		return hamCall("open(address,uint64)", to, delay)
	case "fund":
		if w.kind.usd {
			return hamCall("fund(uint256,uint256)", id, amount)
		}
		return hamCall("fund(uint256)", id)
	case "settle", "submit":
		name := map[string]string{"settle": "settle", "submit": "submitState"}[o.what]
		if w.kind.pq {
			return unhex(nodes.CalldataArgs(name+"(uint256,uint64,uint256,bytes,bytes)", nodes.WordU(int64(o.id)), nodes.WordInt(num(o.nonce).big()), nodes.WordInt(amount.big()), nodes.AbiBytes(o.us.raw), nodes.AbiBytes(o.es.raw)))
		}
		b := hamCall(name+"(uint256,uint64,uint256,(uint8,bytes32,bytes32),(uint8,bytes32,bytes32))", id, num(o.nonce), amount)
		return append(append(b, three(o.us)...), three(o.es)...)
	case "exit":
		if w.kind.pq {
			return unhex(nodes.PQExitCall(new(big.Int).SetUint64(o.id), o.exch, o.us.raw))
		}
		return hamCall("requestExit(uint256)", id)
	case "finalize":
		return hamCall("finalize(uint256)", id)
	case "withdraw":
		return hamCall("withdraw(address)", w.who[o.to].word())
	case "approve":
		return hamCall("approve(address,uint256)", w.vault.word(), amount)
	case "permit":
		return append(hamCall("permit(address,address,uint256,uint256,uint8,bytes32,bytes32)", w.who[o.to].word(), w.vault.word(), amount, num(o.delay)), three(o.us)...)
	case "give":
		return hamCall("transfer(address,uint256)", w.who[o.to].word(), amount)
	case "steal":
		return hamCall("transferFrom(address,address,uint256)", w.who[o.to].word(), w.who[o.from].word(), amount)
	}
	return o.data
}

func (w *hamWorld) at(o hamOp) addr20 {
	switch o.what {
	case "approve", "permit", "give", "steal":
		return w.token
	}
	return w.vault
}

// setCode gives an address with code something else to do when it's paid.
func (w *hamWorld) setCode(i, does int, back hamOp) {
	w.r.code[i], w.r.back[i] = does, back
	at := back
	if back.what == "" {
		at.to = i
	}
	w.log = append(w.log, hamNote{at, does})
	w.m.setCode(w.who[i], hamCode(does, w.at(back), back.value, w.calldataOr(back)))
}

func (w *hamWorld) calldataOr(o hamOp) []byte {
	if o.what == "" {
		return nil
	}
	return w.calldata(o)
}

// hamCode: for hamCallsBack, once at a time (a mark in storage),
// it calls at with data and value, and takes the coins whatever comes of it.
func hamCode(does int, at addr20, value u256, data []byte) []byte {
	switch does {
	case hamTakes:
		return nil
	case hamRefuses:
		return []byte{0x5f, 0x5f, 0xfd}
	case hamBreaks:
		return []byte{0xfe}
	}
	two := func(n int) []byte { return []byte{0x61, byte(n >> 8), byte(n)} }
	val := value.bytes()
	var c []byte
	c = append(c, 0x5f, 0x54, 0x15)                         // storage 0 is 0?
	c = append(c, 0x60, 8, 0x57, 0x00, 0x00, 0x5b)          // go on at 8, else stop
	c = append(c, 0x60, 1, 0x5f, 0x55)                      // storage 0 = 1
	c = append(c, two(len(data))...)                        // length
	c = append(c, two(8+1+4+9+1+5+33+21+2+1+3+1)...)        // where data is in the code
	c = append(c, 0x5f, 0x39)                               // to memory 0
	c = append(c, 0x5f, 0x5f)                               // no answer wanted
	c = append(c, two(len(data))...)                        // length
	c = append(append(append(c, 0x5f), 0x7f), val[:]...)    // from memory 0; value
	c = append(append(c, 0x73), at[:]...)                   // to
	c = append(c, 0x5a, 0xf1, 0x50, 0x5f, 0x5f, 0x55, 0x00) // call; storage 0 = 0; stop
	for len(c) < 8+1+4+9+1+5+33+21+2+1+3+1 {
		c = append(c, 0x00)
	}
	return append(c, data...)
}

// ------------------------------------------------------------------ the moves

func (w *hamWorld) amount(most u256) u256 {
	switch w.rnd.Intn(9) {
	case 0:
		return u256{}
	case 1:
		return most
	case 2:
		return most.add(num(1))
	case 3:
		return wordBig(topWord)
	case 4:
		return num(uint64(w.rnd.Intn(3)))
	}
	if most.zero() {
		return most
	}
	r := u256{w.rnd.Uint64(), w.rnd.Uint64(), w.rnd.Uint64(), w.rnd.Uint64()}
	return wordBig(new(big.Int).Mod(r.big(), most.add(num(1)).big()))
}

// deposit is an amount someone could really put in.
func (w *hamWorld) deposit() u256 {
	switch w.rnd.Intn(6) {
	case 0:
		return num(uint64(w.rnd.Intn(3)))
	case 1:
		return num(w.rnd.Uint64())
	}
	return num(uint64(1+w.rnd.Intn(1000)) * 1e15)
}

func (w *hamWorld) nonce() uint64 {
	switch w.rnd.Intn(12) {
	case 0:
		return ^uint64(0)
	case 1:
		return 0
	}
	return uint64(w.rnd.Intn(6))
}

// someID is a vault's number: mostly one that's still open.
func (w *hamWorld) someID() uint64 {
	n := len(w.r.vaults)
	if n == 0 || w.rnd.Intn(40) == 0 {
		return []uint64{0, 1, w.r.first - 1, w.r.first + uint64(n), ^uint64(0)}[w.rnd.Intn(5)]
	}
	for i := 0; i < 4; i++ {
		if j := w.rnd.Intn(n); !w.r.vaults[j].closed {
			return w.r.first + uint64(j)
		}
	}
	return w.r.first + uint64(w.rnd.Intn(n))
}

func (w *hamWorld) vaultOf(id uint64) (v hamVault) {
	if id >= w.r.first && id-w.r.first < uint64(len(w.r.vaults)) {
		return w.r.vaults[id-w.r.first]
	}
	return v
}

// damage changes a signature a little.
func (w *hamWorld) damage(s hamSig) hamSig {
	if s.raw == nil {
		return s
	}
	s.bad = true
	s.raw = append([]byte(nil), s.raw...)
	if w.kind.pq && w.rnd.Intn(4) == 0 {
		switch w.rnd.Intn(3) {
		case 0:
			s.raw = s.raw[:len(s.raw)-1-w.rnd.Intn(40)]
		case 1:
			s.raw = append(s.raw, make([]byte, 1+w.rnd.Intn(40))...)
		default:
			s.raw = nil
		}
		return s
	}
	s.raw[w.rnd.Intn(len(s.raw))] ^= byte(1 << w.rnd.Intn(8))
	return s
}

// pair is two signatures for o, and what they're for: mostly the right two.
func (w *hamWorld) pair(o *hamOp, what byte) {
	v := w.vaultOf(o.id)
	var have []hamSig
	for _, s := range w.sigs {
		if s.id == o.id && (s.what == 's' || s.what == 't') {
			have = append(have, s)
		}
	}
	find := func(who int, like hamSig) hamSig {
		for _, s := range have {
			if s.who == who && s.what == like.what && s.nonce == like.nonce && s.amount == like.amount {
				return s
			}
		}
		return hamSig{}
	}
	if len(have) == 0 || w.rnd.Intn(4) == 0 { // new ones
		o.nonce, o.amount = w.nonce(), w.amount(v.total)
		o.us = w.sign(hamSig{who: v.user, what: what, id: o.id, nonce: o.nonce, amount: o.amount})
		o.es = w.sign(hamSig{who: v.exch, what: what, id: o.id, nonce: o.nonce, amount: o.amount})
	} else {
		a := have[w.rnd.Intn(len(have))]
		o.nonce, o.amount = a.nonce, a.amount
		o.us, o.es = find(v.user, a), find(v.exch, a)
	}
	any := func() hamSig { return w.sigs[w.rnd.Intn(len(w.sigs))] }
	switch w.rnd.Intn(20) {
	case 0:
		o.us = w.damage(o.us)
	case 1:
		o.es = w.damage(o.es)
	case 2:
		o.us, o.es = o.es, o.us
	case 3:
		o.us = o.es
	case 4:
		o.es = o.us
	case 5:
		o.us = any()
	case 6:
		o.es = any()
	case 7:
		o.amount = w.amount(v.total)
	case 8:
		o.nonce = w.nonce()
	case 9: // one side alone, or a stranger
		o.us = w.sign(hamSig{who: w.rnd.Intn(hamPeople), what: what, id: o.id, nonce: o.nonce, amount: o.amount})
	}
}

func (w *hamWorld) next() hamOp {
	o := hamOp{from: w.rnd.Intn(hamPeople), to: w.rnd.Intn(hamPeople), id: w.someID()}
	v := w.vaultOf(o.id)
	if w.rnd.Intn(4) != 0 { // mostly someone who has to do with it
		o.from = []int{v.user, v.exch}[w.rnd.Intn(2)]
		if o.from == hamVaultA {
			o.from = v.user
		}
	}
	n := w.rnd.Intn(100)
	if len(w.r.vaults) < 3 && w.rnd.Intn(2) == 0 {
		n = 0
	}
	switch {
	case n < 8 && len(w.r.vaults) < 12:
		o.what, o.delay = "open", []uint64{0, 59, 60, 60, 600, 86400, 86400, ^uint64(0)}[w.rnd.Intn(8)]
		if o.delay == ^uint64(0) && w.rnd.Intn(4) != 0 {
			o.delay = 3600
		}
		if r := w.rnd.Intn(30); r == 0 {
			o.to = hamNobody
		} else if r == 1 {
			o.to = hamVaultA
		}
		if w.kind.usd {
			o.amount = w.deposit()
			o.nonce = w.m.now + uint64(w.rnd.Intn(4))*100 // (the permit's last moment)
			if w.rnd.Intn(8) == 0 {
				o.nonce = w.m.now - 1
			}
			if w.rnd.Intn(4) != 0 {
				o.us = w.sign(hamSig{who: o.from, what: 'p', nonce: w.r.permit[o.from], amount: o.amount, until: o.nonce})
			}
			if w.rnd.Intn(15) == 0 {
				o.us = w.damage(o.us)
			}
		} else {
			o.value = w.deposit()
		}
	case n < 18:
		o.what = "fund"
		if w.rnd.Intn(5) != 0 && v.exch != hamVaultA {
			o.from = v.exch
		}
		if w.kind.usd {
			o.amount = w.deposit()
		} else {
			o.value = w.deposit()
		}
	case n < 28:
		o.what = "exit"
		if w.kind.pq {
			o.exch = w.rnd.Intn(2) == 0
			who := v.user
			if o.exch {
				who = v.exch
			}
			if w.rnd.Intn(8) == 0 {
				who = w.rnd.Intn(hamPeople)
			}
			s := hamSig{who: who, what: 'e', id: o.id}
			if w.rnd.Intn(8) == 0 {
				s.id = w.someID()
			}
			o.us = w.sign(s)
			if w.rnd.Intn(10) == 0 {
				o.us = w.damage(o.us)
			}
		}
	case n < 34:
		o.what = "settle"
		w.pair(&o, 't')
	case n < 60:
		o.what = "submit"
		w.pair(&o, 's')
	case n < 72:
		o.what = "finalize"
	case n < 78:
		o.what = "withdraw"
		o.from = w.rnd.Intn(hamPeople)
		if w.rnd.Intn(3) != 0 {
			for i, x := range w.r.owed[:hamPeople] {
				if !x.zero() {
					o.from = i
				}
			}
		}
		if r := w.rnd.Intn(20); r == 0 {
			o.to = hamVaultA
		} else if r == 1 {
			o.to = hamNobody
		}
	case n < 80:
		o.what, o.data = "junk", make([]byte, w.rnd.Intn(80))
		w.rnd.Read(o.data)
	case n < 86 && w.kind.usd:
		o.what = []string{"approve", "permit", "give", "steal"}[w.rnd.Intn(4)]
		o.amount = w.deposit()
		switch o.what {
		case "approve":
			if w.rnd.Intn(4) == 0 {
				o.amount = wordBig(topWord)
			}
		case "permit":
			o.delay = w.m.now + uint64(w.rnd.Intn(3)) - 1
			o.us = w.sign(hamSig{who: o.to, what: 'p', nonce: w.r.permit[o.to], amount: o.amount, until: o.delay})
		case "steal":
			o.amount = o.amount.add(num(1))
			if o.to = w.rnd.Intn(hamPeople + 1); o.to == hamPeople {
				o.to = hamVaultA
			}
		}
	default:
		o.what, o.delay = "wait", []uint64{0, 1, 30, 59, 60, 600, 3600, 86399, 86400}[w.rnd.Intn(9)]
		if v.exitFrom != 0 && !v.closed && w.rnd.Intn(2) == 0 { // right at a window's end
			if end := v.exitFrom + v.delay; end > w.m.now && end-w.m.now < 1<<40 {
				o.delay = end - w.m.now - uint64(w.rnd.Intn(2))
			}
		}
	}
	if o.what != "open" && o.what != "fund" && o.what != "wait" && w.rnd.Intn(60) == 0 {
		o.value = num(1 + uint64(w.rnd.Intn(9)))
	}
	return o
}

// ------------------------------------------------------------------ checking

// step makes a move on both, and says how they differ.
func (w *hamWorld) step(o hamOp) error {
	w.moves.Add(1)
	w.log = append(w.log, hamNote{o, -1})
	want := w.r.do(o)
	if o.what == "wait" {
		w.m.now += o.delay
		return nil
	}
	at := w.at(o)
	_, err := w.m.tx(w.who[o.from], &at, o.value, w.calldata(o))
	if (err == nil) != want {
		if err == nil {
			return fmt.Errorf("the contract allowed it, the rules don't")
		}
		return fmt.Errorf("the rules allow it, the contract doesn't: %v", err)
	}
	if want {
		w.done.Add(1)
	}
	for i := range w.who {
		if got := w.m.at(w.who[i]).balance; got != w.r.coins[i] {
			return fmt.Errorf("address %d has %v wei, the rules say %v", i, got.big(), w.r.coins[i].big())
		}
	}
	if w.vaultOf(o.id).delay != 0 {
		return w.same(o.id)
	}
	return nil
}

// same: the contract's record of a vault is what the rules say.
func (w *hamWorld) same(id uint64) error {
	v, b := w.vaultOf(id), w.ask(w.vault, "vaults(uint256)", num(id))
	want := []u256{w.who[v.user].word(), w.who[v.exch].word(), v.total, v.ud, v.ed, num(v.delay), num(v.exitFrom), num(v.best), v.bestUser, truth(v.hasBest), truth(v.closed)}
	for i, x := range want {
		if got := wordOf(b[32*i : 32*i+32]); got != x {
			return fmt.Errorf("vault %d, field %d is %v, the rules say %v", id, i, got.big(), x.big())
		}
	}
	return nil
}

// all checks everything there is, and that the coins add up by the
// contract's own records, without the rules.
func (w *hamWorld) all() error {
	var in u256
	for i := range w.r.vaults {
		id := w.r.first + uint64(i)
		if err := w.same(id); err != nil {
			return err
		}
		b := w.ask(w.vault, "vaults(uint256)", num(id))
		if wordOf(b[320:352]).zero() {
			in = in.add(wordOf(b[64:96]))
		}
	}
	if n := wordOf(w.ask(w.vault, "nextId()")); n != num(w.r.first+uint64(len(w.r.vaults))) {
		return fmt.Errorf("the next vault would be %v, with %d opened", n.big(), len(w.r.vaults))
	}
	if w.kind.usd {
		for i := range w.who {
			if n := wordOf(w.ask(w.token, "balanceOf(address)", w.who[i].word())); n != w.r.usd[i] {
				return fmt.Errorf("address %d has %v dollars, the rules say %v", i, n.big(), w.r.usd[i].big())
			}
		}
		if has := wordOf(w.ask(w.token, "balanceOf(address)", w.vault.word())); has.less(in) {
			return fmt.Errorf("the contract has %v dollars and holds %v for its vaults", has.big(), in.big())
		}
		return nil
	}
	for i := range w.who {
		n := wordOf(w.ask(w.vault, "owed(address)", w.who[i].word()))
		if n != w.r.owed[i] {
			return fmt.Errorf("address %d is owed %v, the rules say %v", i, n.big(), w.r.owed[i].big())
		}
		in = in.add(n)
	}
	if has := w.m.at(w.vault).balance; has != in {
		return fmt.Errorf("the contract has %v wei, and should have %v", has.big(), in.big())
	}
	return nil
}

// empty closes every vault that's left, the way one side can alone, and
// collects what's owed.
func (w *hamWorld) empty() error {
	for i := range w.r.vaults {
		id := w.r.first + uint64(i)
		v := &w.r.vaults[i]
		if v.closed || v.delay > 1<<40 { // (a window that never ends: the wallets check it first)
			continue
		}
		if v.exitFrom == 0 {
			o := hamOp{what: "exit", from: v.user, id: id}
			if w.kind.pq {
				o.us = w.sign(hamSig{who: v.user, what: 'e', id: id})
			}
			if err := w.must(o); err != nil {
				return err
			}
		}
		if end := v.exitFrom + v.delay; end > w.m.now {
			if err := w.must(hamOp{what: "wait", delay: end - w.m.now}); err != nil {
				return err
			}
		}
		if err := w.must(hamOp{what: "finalize", from: w.rnd.Intn(hamPeople), id: id}); err != nil {
			return err
		}
	}
	for i := 0; i < hamPeople; i++ {
		if !w.r.owed[i].zero() {
			if err := w.must(hamOp{what: "withdraw", from: i, to: w.rnd.Intn(hamCoded)}); err != nil {
				return err
			}
		}
	}
	return w.all()
}

func (w *hamWorld) must(o hamOp) error {
	r := w.r.copy()
	if !r.do(o) {
		return fmt.Errorf("stuck: %s isn't allowed", o)
	}
	return w.step(o)
}

// play is one game: a new contract and a few hundred moves.
func (w *hamWorld) play(moves int) error {
	for i := 0; i < moves; i++ {
		if !w.kind.usd && w.rnd.Intn(12) == 0 { // someone's code changes
			back := w.next()
			back.from = hamCoded + w.rnd.Intn(2)
			if back.what == "wait" || back.what == "junk" {
				back = hamOp{what: "withdraw", from: back.from, to: back.from}
			}
			w.setCode(back.from, w.rnd.Intn(4), back)
		}
		if err := w.step(w.next()); err != nil {
			return err
		}
		if i%25 == 24 {
			if err := w.all(); err != nil {
				return err
			}
		}
	}
	for i := hamCoded; i < hamPeople; i++ {
		w.setCode(i, w.rnd.Intn(3), hamOp{})
	}
	return w.empty()
}

// hammer plays games until the time is up, and answers what went wrong.
func hammer(kind hamKind, long time.Duration, seed int64, game func(w *hamWorld) error) (games, moves, done int64, err error) {
	var g, m, d atomic.Int64
	var once sync.Once
	var wg sync.WaitGroup
	stop := make(chan struct{})
	workers := 4
	if os.Getenv("CASTLEKEEP_HAMMER") != "" {
		workers = max(1, runtime.NumCPU()-2)
	}
	for i := 0; i < workers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			end := time.Now().Add(long)
			for n := int64(0); time.Now().Before(end); n++ {
				select {
				case <-stop:
					return
				default:
				}
				s := seed + int64(i)*1_000_000_000 + n
				w := newHamWorld(kind, s)
				w.moves, w.done = &m, &d
				if e := hamSafely(w, game); e != nil {
					once.Do(func() {
						err = fmt.Errorf("%s, seed %d, move %d: %w\nthe moves before it:\n  %s", kind.name, s, len(w.log), e, w.story(25))
						close(stop)
					})
					return
				}
				g.Add(1)
			}
		}()
	}
	wg.Wait()
	return g.Load(), m.Load(), d.Load(), err
}

func hamSafely(w *hamWorld, game func(w *hamWorld) error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return game(w)
}

func hamLong(t *testing.T) time.Duration {
	if s := os.Getenv("CASTLEKEEP_HAMMER"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	return 3 * time.Second
}

func TestHammerRules(t *testing.T) {
	for _, k := range hamKinds() {
		k := k
		t.Run(k.name, func(t *testing.T) {
			if os.Getenv("CASTLEKEEP_HAMMER") == "" {
				t.Parallel()
			}
			games, moves, done, err := hammer(k, hamLong(t), time.Now().UnixNano(), func(w *hamWorld) error { return w.play(250) })
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%d games, %d moves, %d of them allowed", games, moves, done)
			if games == 0 || done < moves/10 {
				t.Fatal("hardly anything happened")
			}
		})
	}
}

// ------------------------------------------------------------------ one honest side

// honest is one side of a vault, doing what the programs do.
type honest struct {
	w      *hamWorld
	me     int
	other  int
	isUser bool
	id     uint64
	have   []hamOp // states signed by both that it holds, the newest last
	maybe  *hamOp  // one it signed whose other signature it hasn't got
	closed bool    // it signed a settlement: no more trades
	next   uint64
}

func (h *honest) vault() hamVault { return h.w.vaultOf(h.id) }

// trade: a new state, which this side signs only if the vault can pay it. The
// other side may keep its own signature back; then this side signs nothing
// more until it has it (as the wallet does: wallet/finish.go).
func (h *honest) trade() {
	v := h.vault()
	if h.closed || v.closed || v.exitFrom != 0 {
		return
	}
	if h.maybe != nil {
		if h.w.rnd.Intn(3) == 0 {
			h.have, h.maybe = append(h.have, *h.maybe), nil
		}
		return
	}
	o := hamOp{what: "submit", from: h.me, id: h.id, nonce: h.next, amount: h.w.amount(v.total)}
	if v.total.less(o.amount) {
		return
	}
	h.next++
	mine := h.w.sign(hamSig{who: h.me, what: 's', id: h.id, nonce: o.nonce, amount: o.amount})
	theirs := h.w.sign(hamSig{who: h.other, what: 's', id: h.id, nonce: o.nonce, amount: o.amount})
	if o.us, o.es = mine, theirs; !h.isUser {
		o.us, o.es = theirs, mine
	}
	if h.w.rnd.Intn(4) == 0 {
		h.maybe = &o
		return
	}
	h.have = append(h.have, o)
}

// settle signs a settlement of the newest state, and then nothing more.
func (h *honest) settle() {
	v := h.vault()
	if h.closed || v.closed || v.exitFrom != 0 || h.maybe != nil {
		return
	}
	o := hamOp{amount: v.ud}
	if n := len(h.have); n > 0 {
		o = h.have[n-1]
	}
	h.closed = true
	h.w.sign(hamSig{who: h.me, what: 't', id: h.id, nonce: o.nonce, amount: o.amount})
	h.w.sign(hamSig{who: h.other, what: 't', id: h.id, nonce: o.nonce, amount: o.amount})
}

// watch is its watchtower: during an exit window the newest state goes in.
func (h *honest) watch() error {
	v := h.vault()
	n := len(h.have)
	if n == 0 || v.closed || v.exitFrom == 0 || h.w.m.now >= v.exitFrom+v.delay {
		return nil
	}
	o := h.have[n-1]
	if v.hasBest && v.best >= o.nonce {
		return nil
	}
	return h.w.must(o)
}

// shares are what it may end up with: its newest state's, or the one the
// other side has and it doesn't.
func (h *honest) shares() (out []u256) {
	v := h.vault()
	add := func(user u256) {
		if h.isUser {
			out = append(out, user)
		} else {
			out = append(out, v.total.sub(user))
		}
	}
	if n := len(h.have); n > 0 {
		add(h.have[n-1].amount)
	} else {
		add(v.ud)
	}
	if h.maybe != nil {
		add(h.maybe.amount)
	}
	return out
}

func (w *hamWorld) honestGame() error {
	h := &honest{w: w, me: 0, other: 1 + w.rnd.Intn(hamPeople-1), isUser: w.rnd.Intn(2) == 0, id: w.r.first, next: 1}
	open := hamOp{what: "open", from: h.me, to: h.other, delay: []uint64{60, 3600, 86400}[w.rnd.Intn(3)]}
	if !h.isUser {
		open.from, open.to = h.other, h.me
	}
	n := num(uint64(1 + w.rnd.Intn(1_000_000)))
	fund := hamOp{what: "fund", from: open.to, id: h.id}
	if w.kind.usd {
		open.amount, open.nonce = n, w.m.now
		open.us = w.sign(hamSig{who: open.from, what: 'p', amount: n, until: w.m.now})
		if err := w.must(hamOp{what: "approve", from: open.to, amount: wordBig(topWord)}); err != nil {
			return err
		}
	} else {
		open.value = n
	}
	if err := w.must(open); err != nil {
		return err
	}
	has := func() u256 {
		if w.kind.usd {
			return w.r.usd[h.me]
		}
		return w.r.coins[h.me]
	}
	before, put := has(), u256{} // (its own deposit is in already)
	for turn := 0; turn < 120 && !h.vault().closed; turn++ {
		v := h.vault()
		// The honest side.
		switch r := w.rnd.Intn(12); {
		case r < 4:
			h.trade()
		case r == 4 && (h.isUser || !h.closed) && v.exitFrom == 0:
			f := fund
			if n := num(uint64(1 + w.rnd.Intn(1_000_000))); w.kind.usd {
				f.amount = n
			} else {
				f.value = n
			}
			if h.isUser { // (the other side's move: it may not be able to)
				if err := w.step(f); err != nil {
					return err
				}
				break
			}
			if err := w.must(f); err != nil {
				return err
			}
			put = put.add(f.amount).add(f.value)
		case r == 5 && turn > 20:
			h.settle()
		case r == 6 && turn > 30 && v.exitFrom == 0:
			if err := w.must(h.exit()); err != nil {
				return err
			}
		}
		if w.rnd.Intn(2) == 0 {
			if err := h.watch(); err != nil {
				return err
			}
		}
		// Everyone else, with every signature there is (and no more of its).
		if !w.kind.usd && w.rnd.Intn(8) == 0 {
			if back, ok := h.theirs(); ok && back.what != "wait" && back.what != "junk" {
				back.from = hamCoded + w.rnd.Intn(2)
				w.setCode(back.from, w.rnd.Intn(4), back)
			}
		}
		o, ok := h.theirs()
		if !ok {
			continue
		}
		if o.what == "wait" {
			if v := h.vault(); v.exitFrom != 0 && w.m.now+o.delay >= v.exitFrom+v.delay {
				if err := h.watch(); err != nil { // it looks at least once in every window
					return err
				}
			}
		}
		if err := w.step(o); err != nil {
			return err
		}
	}
	// Alone, whatever the others did: ask to leave, put the newest state in,
	// wait, and collect.
	if v := h.vault(); !v.closed {
		if v.exitFrom == 0 {
			if err := w.must(h.exit()); err != nil {
				return err
			}
		}
		if err := h.watch(); err != nil {
			return err
		}
		if end := h.vault().exitFrom + v.delay; end > w.m.now {
			if err := w.must(hamOp{what: "wait", delay: end - w.m.now}); err != nil {
				return err
			}
		}
		if err := w.must(hamOp{what: "finalize", from: h.me, id: h.id}); err != nil {
			return err
		}
	}
	got := has().add(put).sub(before)
	if !slices.Contains(h.shares(), got) {
		var may []string
		for _, s := range h.shares() {
			may = append(may, s.big().String())
		}
		return fmt.Errorf("the honest side (user: %v) got %v, and its newest state says %s", h.isUser, got.big(), strings.Join(may, " or "))
	}
	return w.all()
}

// theirs is a move by anyone else: not one the honest side would have to
// make, or that needs a signature it never gave. (Presents to it are left out
// too: they'd only confuse the count.)
func (h *honest) theirs() (hamOp, bool) {
	w := h.w
	o := w.next()
	w.sigs = slices.DeleteFunc(w.sigs, func(s hamSig) bool { return s.who == h.me && !h.signed(s) })
	if o.from == h.me {
		o.from = h.other
	}
	for _, s := range []hamSig{o.us, o.es} {
		if s.raw != nil && s.who == h.me && !h.signed(s) {
			return o, false
		}
	}
	switch o.what {
	case "permit", "give", "open", "withdraw":
		return o, o.to != h.me
	}
	return o, true
}

// signed: s is something the honest side really signed.
func (h *honest) signed(s hamSig) bool {
	if s.id != h.id || s.bad {
		return s.bad
	}
	if s.what == 't' {
		return h.closed && s.amount == h.settled().amount && s.nonce == h.settled().nonce
	}
	if s.what != 's' {
		return s.what == 'p'
	}
	all := h.have
	if h.maybe != nil {
		all = append(all[:len(all):len(all)], *h.maybe)
	}
	for _, o := range all {
		if o.nonce == s.nonce && o.amount == s.amount {
			return true
		}
	}
	return false
}

func (h *honest) settled() hamOp {
	if n := len(h.have); n > 0 {
		return h.have[n-1]
	}
	return hamOp{amount: h.vault().ud}
}

func (h *honest) exit() hamOp {
	o := hamOp{what: "exit", from: h.me, id: h.id, exch: !h.isUser}
	if h.w.kind.pq {
		o.us = h.w.sign(hamSig{who: h.me, what: 'e', id: h.id})
		h.w.sigs = h.w.sigs[:len(h.w.sigs)-1]
	}
	return o
}

func TestHammerHonest(t *testing.T) {
	for _, k := range hamKinds() {
		k := k
		t.Run(k.name, func(t *testing.T) {
			if os.Getenv("CASTLEKEEP_HAMMER") == "" {
				t.Parallel()
			}
			games, moves, done, err := hammer(k, hamLong(t), time.Now().UnixNano(), (*hamWorld).honestGame)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%d games, %d moves, %d of them allowed", games, moves, done)
			if games == 0 {
				t.Fatal("no game ended")
			}
		})
	}
}

// ------------------------------------------------------------------ is it any good?

// Mistakes that could be in the contracts. Each has to be found.
var hamMistakes = []struct{ in, from, to string }{
	{"2 PQ2 USD", "nonce > v.bestNonce", "nonce >= v.bestNonce"},
	{"2 PQ2 USD", "!v.hasBest || nonce > v.bestNonce", "true"},
	{"2 PQ2 USD", "block.timestamp < uint256(v.exitStart) + v.exitDelay", "block.timestamp <= uint256(v.exitStart) + v.exitDelay"},
	{"2 PQ2 USD", "block.timestamp >= uint256(v.exitStart) + v.exitDelay", "block.timestamp + 1 >= uint256(v.exitStart) + v.exitDelay"},
	{"2 PQ2 USD", "v.hasBest ? v.bestUser : v.userDeposit", "v.bestUser"},
	{"2 PQ2 USD", "v.closed = true;", ""},
	{"2 PQ2 USD", "\"castlekeep-settle\"", "\"castlekeep-state\""},
	{"2 PQ2 USD", "require(v.exitStart == 0, \"an exit is in progress\");", ""},
	{"2 PQ2 USD", "require(v.exitStart == 0, \"an exit was already requested\");", ""},
	{"2 PQ2 USD", "block.chainid, address(this), id, nonce, userAmount", "block.chainid, address(this), nonce, userAmount"},
	{"2 USD", "require(msg.sender == v.user || msg.sender == v.exchange, \"only the user or exchange can do this\");", ""},
	{"2 USD", "require(ecrecover(h, es.v, es.r, es.s) == v.exchange, \"missing a valid exchange signature\");", ""},
	{"PQ2", "require(verify(k.exchange, message, es), \"missing a valid exchange signature\");", ""},
	{"PQ2", "\"castlekeep-exit\", block.chainid, address(this), id", "\"castlekeep-exit\", block.chainid, address(this)"},
	{"PQ2", "if (sig.length != SIG_LEN) return false;", ""},
	{"PQ2", "csum := add(csum, sub(15, a))", ""},
	{"2 PQ2", "owed[msg.sender] = 0;\n        (bool ok,) = to.call{value: amount}(\"\");\n        require(ok, \"payment failed\");", "(bool ok,) = to.call{value: amount}(\"\");\n        require(ok, \"payment failed\");\n        owed[msg.sender] = 0;"},
	{"2 PQ2", "owed[to] += amount;", "owed[to] = amount;"},
	{"2 PQ2", "owed[to] += amount;", ""},
	{"2 PQ2", "v.closed = true;\n        _pay(id, v.user, userAmount);", "_pay(id, v.user, userAmount);\n        v.closed = true;"},
	{"2 PQ2 USD", "require(userAmount <= v", "require(true || userAmount <= v"},
	{"USD", "require(token.transferFrom(msg.sender, address(this), amount), \"couldn't take the dollars\");\n        emit Funded", "emit Funded"},
}

func TestHammerCatches(t *testing.T) {
	dir := os.Getenv("USERPROFILE")
	if dir == "" {
		dir, _ = os.UserHomeDir()
	}
	solc := filepath.Join(dir, "castlekeep-eth", "node_modules", "solc")
	if _, err := os.Stat(solc); err != nil {
		t.Skip("Hardhat's compiler isn't installed")
	}
	kinds := map[string]hamKind{}
	for _, k := range hamKinds() {
		kinds[strings.TrimPrefix(k.file, "CastleVault")] = k
	}
	compiler, err := filepath.Abs("contract/compile.js")
	if err != nil {
		t.Fatal(err)
	}
	few := make(chan bool, 6)
	for _, x := range hamMistakes {
		x := x
		for _, in := range strings.Fields(x.in) {
			in, k := in, kinds[in]
			t.Run(in+" "+x.to, func(t *testing.T) {
				t.Parallel()
				few <- true
				defer func() { <-few }()
				src, err := os.ReadFile("contract/" + k.file + ".sol")
				if err != nil {
					t.Fatal(err)
				}
				text := strings.ReplaceAll(string(src), "\r\n", "\n")
				if !strings.Contains(text, x.from) {
					t.Fatalf("%q isn't in %s any more", x.from, k.file)
				}
				at := t.TempDir()
				if err := os.WriteFile(filepath.Join(at, k.file+".sol"), []byte(strings.ReplaceAll(text, x.from, x.to)), 0o600); err != nil {
					t.Fatal(err)
				}
				if out, err := exec.Command("node", compiler, solc, at, k.file).CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				bin, err := os.ReadFile(filepath.Join(at, k.file+".bin"))
				if err != nil {
					t.Fatal(err)
				}
				k.bin = string(bin)
				_, moves, _, err := hammer(k, 20*time.Second, 1, func(w *hamWorld) error { return w.play(250) })
				if err == nil {
					t.Fatalf("not found in %d moves", moves)
				}
				first, _, _ := strings.Cut(err.Error(), "\n")
				t.Logf("found after %d moves: %s", moves, first)
			})
		}
	}
}

// ------------------------------------------------------------------ the small machine

func TestHammerWords(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	mod := new(big.Int).Add(topWord, big.NewInt(1))
	odd := []uint64{0, 1, 2, 1 << 63, ^uint64(0), ^uint64(0) - 1}
	some := func() (w u256) {
		for i := range w {
			if w[i] = rnd.Uint64(); rnd.Intn(2) == 0 {
				w[i] = odd[rnd.Intn(len(odd))]
			}
		}
		return w
	}
	for i := 0; i < 20000; i++ {
		a, b, n := some(), some(), uint64(rnd.Intn(260))
		x, y := a.big(), b.big()
		for what, p := range map[string][2]*big.Int{
			"add": {a.add(b).big(), new(big.Int).Mod(new(big.Int).Add(x, y), mod)},
			"sub": {a.sub(b).big(), new(big.Int).Mod(new(big.Int).Sub(x, y), mod)},
			"mul": {a.mul(b).big(), new(big.Int).Mod(new(big.Int).Mul(x, y), mod)},
			"shl": {a.shl(n).big(), new(big.Int).Mod(new(big.Int).Lsh(x, uint(n)), mod)},
			"shr": {a.shr(n).big(), new(big.Int).Rsh(x, uint(n))},
			"not": {a.not().big(), new(big.Int).Sub(topWord, x)},
		} {
			if p[0].Cmp(p[1]) != 0 {
				t.Fatalf("%s of %v and %v (%d): %v, want %v", what, x, y, n, p[0], p[1])
			}
		}
		if a.less(b) != (x.Cmp(y) < 0) || wordBig(x) != a {
			t.Fatalf("%v and %v", x, y)
		}
	}
}

// The same moves on Hardhat's Ethereum and on the small machine.
func TestHammerMachine(t *testing.T) {
	ee := engine(t, "eth").(*demo.EthDemo).EthEngine
	for _, k := range hamKinds() {
		k := k
		t.Run(k.name, func(t *testing.T) { hamCompare(t, ee, k) })
	}
}

func hamCompare(t *testing.T, ee *nodes.EthEngine, k hamKind) {
	call := func(method string, params ...any) json.RawMessage {
		t.Helper()
		out, err := ee.Call(method, params...)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return out
	}
	str := func(raw json.RawMessage) (s string) {
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	hexOf := func(b []byte) string { return "0x" + hex.EncodeToString(b) }
	quant := func(w u256) string { return "0x" + w.big().Text(16) }
	seed := time.Now().UnixNano()
	w := newHamWorld(k, seed)
	w.m.recover = nil
	w.m.chainID, _ = wordOf(unhex(evenHex(str(call("eth_chainId"))))).small()
	// Real keys (new ones each time, so their addresses are clean).
	keys := make([]*btcec.PrivateKey, hamPeople)
	for i := range keys {
		keys[i], _ = btcec.PrivKeyFromBytes(nodes.Keccak([]byte("hammer key"), num(uint64(seed)).bytesOf(), []byte{byte(i)}))
		copy(w.who[i][:], unhex(nodes.EthAddress(keys[i])))
	}
	// The same contract on both, at the address Hardhat gives it.
	from := w.who[0].String()
	for i := 0; i < hamPeople; i++ {
		call(ee.Client+"_setBalance", w.who[i].String(), quant(wordBig(new(big.Int).Lsh(big.NewInt(1), 90))))
		call(ee.Client+"_impersonateAccount", w.who[i].String())
		w.setCoins(i, wordBig(new(big.Int).Lsh(big.NewInt(1), 90)))
	}
	call(ee.Client+"_setBalance", w.who[hamNobody].String(), "0x0") // (the last contract's may have been sent there)
	type receipt struct {
		Status, ContractAddress string
		Logs                    []json.RawMessage
	}
	send := func(from addr20, to *addr20, value u256, data []byte) receipt {
		p := map[string]string{"from": from.String(), "data": hexOf(data), "value": quant(value), "gas": "0x7a1200", "gasPrice": "0x0"}
		if to != nil {
			p["to"] = to.String()
		}
		hash := str(call("eth_sendTransaction", p))
		w.m.now++
		call("evm_setNextBlockTimestamp", quant(num(w.m.now)))
		call("evm_mine")
		var r receipt
		if err := json.Unmarshal(call("eth_getTransactionReceipt", hash), &r); err != nil || r.Status == "" {
			t.Fatalf("no receipt: %v", err)
		}
		return r
	}
	var head struct{ Timestamp string }
	if err := json.Unmarshal(call("eth_getBlockByNumber", "latest", false), &head); err != nil {
		t.Fatal(err)
	}
	w.m.now, _ = wordOf(unhex(evenHex(head.Timestamp))).small()
	w.m.now += 10
	call(ee.Client+"_setNextBlockBaseFeePerGas", "0x0")
	r := send(w.who[0], nil, u256{}, unhex(k.bin))
	if r.Status != "0x1" {
		t.Fatal("the contract couldn't be put up")
	}
	copy(w.vault[:], unhex(r.ContractAddress))
	w.who[hamVaultA] = w.vault
	w.m.at(w.vault).nonce = 1
	w.m.setCode(w.vault, unhex(k.bin))
	out, err := w.m.run(w.who[0], w.vault, u256{}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	w.m.setCode(w.vault, out)
	w.r = hamModel{kind: k, coins: w.r.coins}
	w.r.first, _ = wordOf(w.ask(w.vault, "nextId()")).small()
	if k.usd {
		w.token = wordOf(w.ask(w.vault, "token()")).addr()
		for i := 0; i < hamPeople; i++ {
			d := hamCall("mint(address,uint256)", w.who[i].word(), num(1e19))
			send(w.who[i], &w.token, u256{}, d)
			if _, err := w.m.tx(w.who[i], &w.token, u256{}, d); err != nil {
				t.Fatal(err)
			}
			w.r.usd[i] = num(1e19)
		}
	}
	w.real = func(who int, hash []byte) []byte {
		s := nodes.SignDigest(keys[who], hash)
		v := num(uint64(s[64])).bytes()
		return joined(v[:], s[:64])
	}
	same := func(at addr20, sig string, words ...u256) {
		t.Helper()
		d := hamCall(sig, words...)
		got := unhex(str(call("eth_call", map[string]string{"to": at.String(), "data": hexOf(d)}, "latest")))
		if mine := w.ask(at, sig, words...); string(mine) != string(got) {
			t.Fatalf("seed %d: %s: Hardhat says %x, the small machine %x\n%s", seed, sig, got, mine, w.story(1000))
		}
	}
	moves, allowed := 0, 0
	// (On a busy computer the one-time keys alone can take the six seconds.)
	for from := time.Now(); moves < 400 && (allowed < 20 && time.Since(from) < 2*time.Minute || time.Since(from) < 6*time.Second); {
		if !k.usd && w.rnd.Intn(12) == 0 {
			i, does := hamCoded+w.rnd.Intn(2), w.rnd.Intn(3)
			w.setCode(i, does, hamOp{})
			call(ee.Client+"_setCode", w.who[i].String(), hexOf(w.m.at(w.who[i]).code))
		}
		w.r.now = w.m.now
		o := w.next()
		if o.what == "wait" {
			w.m.now += o.delay
			continue
		}
		moves++
		at := w.at(o)
		d := w.calldata(o)
		w.log = append(w.log, hamNote{o, -1})
		r := send(w.who[o.from], &at, o.value, d)
		w.r.now, w.m.logs = w.m.now, 0
		if w.r.do(o) != (r.Status == "0x1") {
			_, err := ee.Call("eth_call", map[string]string{"from": w.who[o.from].String(), "to": at.String(), "data": hexOf(d), "value": quant(o.value), "gas": "0x7a1200"}, "latest")
			t.Fatalf("seed %d: Hardhat and the rules don't agree (%s, asked again: %v)\n%s", seed, r.Status, err, w.story(1000))
		}
		if _, err := w.m.tx(w.who[o.from], &at, o.value, d); (err == nil) != (r.Status == "0x1") {
			t.Fatalf("seed %d: Hardhat says %s, the small machine %v\n%s", seed, r.Status, err, w.story(1000))
		}
		if r.Status == "0x1" {
			if allowed++; len(r.Logs) != w.m.logs {
				t.Fatalf("seed %d: %d events on Hardhat, %d here", seed, len(r.Logs), w.m.logs)
			}
			same(w.vault, "vaults(uint256)", num(o.id))
			for _, i := range []int{o.from, o.to, hamVaultA} {
				if got := str(call("eth_getBalance", w.who[i].String(), "latest")); got != quant(w.m.at(w.who[i]).balance) {
					t.Fatalf("seed %d: address %d has %s on Hardhat, %s here\n%s", seed, i, got, quant(w.m.at(w.who[i]).balance), w.story(1000))
				}
				if k.usd {
					same(w.token, "balanceOf(address)", w.who[i].word())
				} else {
					same(w.vault, "owed(address)", w.who[i].word())
				}
			}
		}
	}
	if allowed < 10 {
		t.Fatalf("only %d of %d moves were allowed", allowed, moves)
	}
	t.Logf("%d moves (%d allowed), the same on both; from %s", moves, allowed, from)
}

func joined(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func evenHex(s string) string {
	if s = strings.TrimPrefix(s, "0x"); len(s)%2 == 1 {
		s = "0" + s
	}
	return s
}
