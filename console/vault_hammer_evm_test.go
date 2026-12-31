//go:build !js

package main

// A small Ethereum machine that runs the vault contracts' real compiled code
// inside a test, thousands of transactions a second, so vault_hammer_test.go
// can try millions of moves. It knows only what these contracts use, doesn't
// count gas (a run-away program is stopped after a number of steps) and has no
// blocks, only a clock. TestHammerMachine runs the same moves on Hardhat and
// here, and both have to say the same. Test networks only.

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"math/bits"

	"castlekeep-console/nodes"
)

// u256 is a word, lowest part first.
type u256 [4]uint64

func num(n uint64) u256 { return u256{n} }

func wordOf(b []byte) (w u256) { // big-endian, at most 32 bytes
	var full [32]byte
	copy(full[32-len(b):], b)
	for i := range w {
		w[i] = binary.BigEndian.Uint64(full[24-8*i:])
	}
	return w
}

func (w u256) bytes() (b [32]byte) {
	for i := range w {
		binary.BigEndian.PutUint64(b[24-8*i:], w[i])
	}
	return b
}

func (w u256) big() *big.Int { b := w.bytes(); return new(big.Int).SetBytes(b[:]) }

func wordBig(n *big.Int) u256 {
	var b [32]byte
	new(big.Int).And(n, topWord).FillBytes(b[:])
	return wordOf(b[:])
}

var topWord = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))

func (w u256) zero() bool { return w[0]|w[1]|w[2]|w[3] == 0 }

func (w u256) small() (uint64, bool) { return w[0], w[1]|w[2]|w[3] == 0 }

func (a u256) add(b u256) (r u256) { r, _ = a.addOver(b); return r }

func (a u256) addOver(b u256) (r u256, over bool) {
	var c uint64
	for i := range r {
		r[i], c = bits.Add64(a[i], b[i], c)
	}
	return r, c != 0
}

func (a u256) sub(b u256) (r u256) {
	var c uint64
	for i := range r {
		r[i], c = bits.Sub64(a[i], b[i], c)
	}
	return r
}

func (a u256) less(b u256) bool {
	var c uint64
	for i := range a {
		_, c = bits.Sub64(a[i], b[i], c)
	}
	return c != 0
}

func (a u256) mul(b u256) (r u256) {
	for i := 0; i < 4; i++ {
		var carry uint64
		for j := 0; i+j < 4; j++ {
			hi, lo := bits.Mul64(a[i], b[j])
			lo, c := bits.Add64(lo, r[i+j], 0)
			hi += c
			lo, c = bits.Add64(lo, carry, 0)
			hi += c
			r[i+j], carry = lo, hi
		}
	}
	return r
}

func (a u256) shl(n uint64) (r u256) {
	if n >= 256 {
		return r
	}
	w, s := int(n/64), n%64
	for i := 3; i >= w; i-- {
		r[i] = a[i-w] << s
		if s > 0 && i > w {
			r[i] |= a[i-w-1] >> (64 - s)
		}
	}
	return r
}

func (a u256) shr(n uint64) (r u256) {
	if n >= 256 {
		return r
	}
	w, s := int(n/64), n%64
	for i := 0; i+w < 4; i++ {
		r[i] = a[i+w] >> s
		if s > 0 && i+w+1 < 4 {
			r[i] |= a[i+w+1] << (64 - s)
		}
	}
	return r
}

func (a u256) not() u256 { return u256{^a[0], ^a[1], ^a[2], ^a[3]} }

func truth(b bool) u256 {
	if b {
		return u256{1}
	}
	return u256{}
}

type addr20 [20]byte

func (a addr20) word() u256     { return wordOf(a[:]) }
func (a addr20) String() string { return "0x" + hex.EncodeToString(a[:]) }

func (w u256) addr() (a addr20) { b := w.bytes(); copy(a[:], b[12:]); return a }

type evmAcct struct {
	balance u256
	nonce   uint64
	code    []byte
	jumps   []bool // where a jump may land
	store   map[u256]u256
}

// evm is the machine: every account, and the clock.
type evm struct {
	accts   map[addr20]*evmAcct
	now     uint64
	chainID uint64
	undo    []func()
	steps   int
	depth   int
	// recover answers ecrecover (nil: the real thing).
	recover func(hash [32]byte, v, r, s u256) (addr20, bool)
	origin  addr20
	logs    int
	lastErr string // why the last call failed, if the contract said
}

const evmMostSteps = 2_000_000

func newEVM() *evm {
	return &evm{accts: map[addr20]*evmAcct{}, now: 1_800_000_000, chainID: 31337}
}

func (m *evm) at(a addr20) *evmAcct {
	x := m.accts[a]
	if x == nil {
		x = &evmAcct{store: map[u256]u256{}}
		m.accts[a] = x
	}
	return x
}

func (m *evm) setCode(a addr20, code []byte) {
	x := m.at(a)
	x.code, x.jumps = code, make([]bool, len(code))
	for i := 0; i < len(code); i++ {
		if op := code[i]; op == 0x5b {
			x.jumps[i] = true
		} else if op >= 0x60 && op <= 0x7f {
			i += int(op - 0x5f)
		}
	}
}

func (m *evm) back(to int) {
	for len(m.undo) > to {
		m.undo[len(m.undo)-1]()
		m.undo = m.undo[:len(m.undo)-1]
	}
}

func (m *evm) move(from, to addr20, v u256) bool {
	if v.zero() {
		return true
	}
	f, t := m.at(from), m.at(to)
	if f.balance.less(v) {
		return false
	}
	fb := f.balance
	f.balance = fb.sub(v)
	m.undo = append(m.undo, func() { f.balance = fb })
	tb := t.balance
	t.balance = tb.add(v)
	m.undo = append(m.undo, func() { t.balance = tb })
	return true
}

var errEVM = errors.New("reverted")

// tx is a transaction: a call (or, with to nil, a new contract). It changes
// nothing if it fails.
func (m *evm) tx(from addr20, to *addr20, value u256, data []byte) (out []byte, err error) {
	m.undo, m.steps, m.depth, m.origin, m.lastErr = m.undo[:0], 0, 0, from, ""
	if to == nil {
		a, out, err := m.create(from, value, data)
		if err != nil {
			return out, err
		}
		return a[:], nil
	}
	return m.callTo(from, *to, value, data, false)
}

func newAddr(from addr20, nonce uint64) (a addr20) {
	n := []byte{0x80}
	if nonce > 0 && nonce < 0x80 {
		n = []byte{byte(nonce)}
	} else if nonce >= 0x80 {
		panic("too many contracts for this small machine")
	}
	copy(a[:], nodes.Keccak([]byte{0xd6, 0x94}, from[:], n)[12:])
	return a
}

func (m *evm) create(from addr20, value u256, code []byte) (addr20, []byte, error) {
	f := m.at(from)
	a := newAddr(from, f.nonce)
	f.nonce++
	m.undo = append(m.undo, func() { f.nonce-- })
	mark := len(m.undo)
	x := m.at(a)
	x.nonce = 1
	if !m.move(from, a, value) {
		return a, nil, errEVM
	}
	m.setCode(a, code)
	out, err := m.run(from, a, value, nil, false)
	if err != nil {
		m.back(mark)
		x.code, x.jumps = nil, nil
		return a, out, err
	}
	m.setCode(a, out)
	return a, nil, nil
}

func (m *evm) callTo(from, to addr20, value u256, data []byte, static bool) ([]byte, error) {
	if m.depth >= 1024 {
		return nil, errEVM
	}
	if to == (addr20{19: 1}) {
		return m.ecrecover(data), nil
	}
	mark := len(m.undo)
	if !m.move(from, to, value) {
		return nil, errEVM
	}
	if len(m.at(to).code) == 0 {
		return nil, nil
	}
	m.depth++
	out, err := m.run(from, to, value, data, static)
	m.depth--
	if err != nil {
		m.back(mark)
	}
	return out, err
}

func (m *evm) ecrecover(in []byte) []byte {
	var b [128]byte
	copy(b[:], in)
	var h [32]byte
	copy(h[:], b[:32])
	v, r, s := wordOf(b[32:64]), wordOf(b[64:96]), wordOf(b[96:128])
	ask := m.recover
	if ask == nil {
		ask = realRecover
	}
	a, ok := ask(h, v, r, s)
	if !ok {
		return nil
	}
	w := a.word().bytes()
	return w[:]
}

// run runs a contract's code.
func (m *evm) run(caller, self addr20, value u256, data []byte, static bool) ([]byte, error) {
	x := m.at(self)
	code, jumps := x.code, x.jumps
	st := make([]u256, 0, 64)
	var mem, ret []byte
	fail := func(why string) ([]byte, error) { return nil, fmt.Errorf("%w: %s", errEVM, why) }
	var bad bool
	pop := func() (w u256) {
		if len(st) == 0 {
			bad = true
			return w
		}
		w = st[len(st)-1]
		st = st[:len(st)-1]
		return w
	}
	push := func(w u256) { st = append(st, w) }
	// room makes sure memory reaches off+n.
	room := func(off, n u256) (o, l int) {
		if n.zero() {
			return 0, 0
		}
		a, ok1 := off.small()
		b, ok2 := n.small()
		if !ok1 || !ok2 || a > 1<<20 || b > 1<<20 {
			bad = true
			return 0, 0
		}
		if need := int(a+b+31) / 32 * 32; need > len(mem) {
			mem = append(mem, make([]byte, need-len(mem))...)
		}
		return int(a), int(b)
	}
	// from is n bytes of b at off, with zeros where it ends.
	from := func(b []byte, off u256, n int) []byte {
		out := make([]byte, n)
		if a, ok := off.small(); ok && a < uint64(len(b)) {
			copy(out, b[a:])
		}
		return out
	}
	for pc := 0; ; pc++ {
		if m.steps++; m.steps > evmMostSteps {
			return fail("it never ends")
		}
		if bad || len(st) > 1024 {
			return fail("bad stack or memory")
		}
		if pc >= len(code) {
			return nil, nil
		}
		op := code[pc]
		switch {
		case op >= 0x5f && op <= 0x7f: // PUSH0..PUSH32
			n := int(op - 0x5f)
			end := min(pc+1+n, len(code))
			w := wordOf(code[pc+1 : end])
			if end < pc+1+n {
				w = w.shl(uint64(8 * (pc + 1 + n - end)))
			}
			push(w)
			pc += n
			continue
		case op >= 0x80 && op <= 0x8f: // DUP
			n := int(op-0x80) + 1
			if len(st) < n {
				return fail("stack")
			}
			push(st[len(st)-n])
			continue
		case op >= 0x90 && op <= 0x9f: // SWAP
			n := int(op-0x90) + 1
			if len(st) < n+1 {
				return fail("stack")
			}
			t := len(st) - 1
			st[t], st[t-n] = st[t-n], st[t]
			continue
		case op >= 0xa0 && op <= 0xa4: // LOG
			if static {
				return fail("a static call that writes")
			}
			room(pop(), pop())
			for i := 0; i < int(op-0xa0); i++ {
				pop()
			}
			m.logs++
			continue
		}
		switch op {
		case 0x00: // STOP
			return nil, nil
		case 0x01:
			push(pop().add(pop()))
		case 0x02:
			push(pop().mul(pop()))
		case 0x03:
			a, b := pop(), pop()
			push(a.sub(b))
		case 0x04, 0x06: // DIV, MOD
			a, b := pop(), pop()
			if b.zero() {
				push(u256{})
			} else if op == 0x04 {
				push(wordBig(new(big.Int).Div(a.big(), b.big())))
			} else {
				push(wordBig(new(big.Int).Mod(a.big(), b.big())))
			}
		case 0x0a: // EXP
			a, b := pop(), pop()
			push(wordBig(new(big.Int).Exp(a.big(), b.big(), new(big.Int).Add(topWord, big.NewInt(1)))))
		case 0x10:
			a, b := pop(), pop()
			push(truth(a.less(b)))
		case 0x11:
			a, b := pop(), pop()
			push(truth(b.less(a)))
		case 0x12, 0x13: // SLT, SGT
			a, b := pop(), pop()
			if op == 0x13 {
				a, b = b, a
			}
			a[3] ^= 1 << 63
			b[3] ^= 1 << 63
			push(truth(a.less(b)))
		case 0x14:
			push(truth(pop() == pop()))
		case 0x15:
			push(truth(pop().zero()))
		case 0x16, 0x17, 0x18: // AND, OR, XOR
			a, b := pop(), pop()
			for i := range a {
				switch op {
				case 0x16:
					a[i] &= b[i]
				case 0x17:
					a[i] |= b[i]
				default:
					a[i] ^= b[i]
				}
			}
			push(a)
		case 0x19:
			push(pop().not())
		case 0x1a: // BYTE
			i, w := pop(), pop()
			if n, ok := i.small(); ok && n < 32 {
				b := w.bytes()
				push(num(uint64(b[n])))
			} else {
				push(u256{})
			}
		case 0x1b, 0x1c: // SHL, SHR
			n, w := pop(), pop()
			by, ok := n.small()
			if !ok || by > 256 {
				by = 256
			}
			if op == 0x1b {
				push(w.shl(by))
			} else {
				push(w.shr(by))
			}
		case 0x20:
			o, n := room(pop(), pop())
			push(wordOf(nodes.Keccak(mem[o : o+n])))
		case 0x30:
			push(self.word())
		case 0x31:
			push(m.at(pop().addr()).balance)
		case 0x32:
			push(m.origin.word())
		case 0x33:
			push(caller.word())
		case 0x34:
			push(value)
		case 0x35:
			push(wordOf(from(data, pop(), 32)))
		case 0x36:
			push(num(uint64(len(data))))
		case 0x37, 0x39, 0x3e: // CALLDATACOPY, CODECOPY, RETURNDATACOPY
			to, off, n := pop(), pop(), pop()
			o, l := room(to, n)
			src := map[byte][]byte{0x37: data, 0x39: code, 0x3e: ret}[op]
			if op == 0x3e {
				if end, over := off.addOver(n); over || num(uint64(len(ret))).less(end) {
					return fail("past the answer's end")
				}
			}
			copy(mem[o:o+l], from(src, off, l))
		case 0x38:
			push(num(uint64(len(code))))
		case 0x3b:
			push(num(uint64(len(m.at(pop().addr()).code))))
		case 0x3d:
			push(num(uint64(len(ret))))
		case 0x42:
			push(num(m.now))
		case 0x46:
			push(num(m.chainID))
		case 0x47:
			push(x.balance)
		case 0x50:
			pop()
		case 0x51:
			o, _ := room(pop(), num(32))
			if !bad {
				push(wordOf(mem[o : o+32]))
			}
		case 0x52:
			o, _ := room(pop(), num(32))
			w := pop().bytes()
			if !bad {
				copy(mem[o:], w[:])
			}
		case 0x53:
			o, _ := room(pop(), num(1))
			w := pop()
			if !bad {
				mem[o] = byte(w[0])
			}
		case 0x54:
			push(x.store[pop()])
		case 0x55:
			if static {
				return fail("a static call that writes")
			}
			k, v := pop(), pop()
			was, had := x.store[k]
			if was != v {
				x.store[k] = v
				m.undo = append(m.undo, func() {
					if had {
						x.store[k] = was
					} else {
						delete(x.store, k)
					}
				})
			}
		case 0x56, 0x57: // JUMP, JUMPI
			to := pop()
			if op == 0x57 && pop().zero() {
				continue
			}
			n, ok := to.small()
			if !ok || n >= uint64(len(code)) || !jumps[n] {
				return fail("a bad jump")
			}
			pc = int(n) - 1
		case 0x5a: // GAS: plenty, always
			push(num(30_000_000))
		case 0x5b:
		case 0x5e: // MCOPY
			to, off, n := pop(), pop(), pop()
			a, _ := room(off, n)
			o, l := room(to, n)
			copy(mem[o:o+l], append([]byte(nil), mem[a:a+l]...))
		case 0xf0: // CREATE
			if static {
				return fail("a static call that writes")
			}
			v, off, n := pop(), pop(), pop()
			o, l := room(off, n)
			m.depth++
			a, out, err := m.create(self, v, append([]byte(nil), mem[o:o+l]...))
			m.depth--
			if ret = nil; err != nil {
				ret = out
				push(u256{})
			} else {
				push(a.word())
			}
		case 0xf1, 0xfa: // CALL, STATICCALL
			pop() // gas: as much as it wants, which is more than it would really get
			to := pop().addr()
			var v u256
			if op == 0xf1 {
				v = pop()
			}
			inO, inN := pop(), pop()
			outO, outN := pop(), pop()
			io, il := room(inO, inN)
			oo, ol := room(outO, outN)
			if bad {
				return fail("bad stack or memory")
			}
			if static && !v.zero() {
				return fail("a static call that pays")
			}
			out, err := m.callTo(self, to, v, append([]byte(nil), mem[io:io+il]...), static || op == 0xfa)
			ret = out
			copy(mem[oo:oo+ol], out)
			push(truth(err == nil))
		case 0xf3, 0xfd: // RETURN, REVERT
			o, n := room(pop(), pop())
			if bad {
				return fail("bad stack or memory")
			}
			out := append([]byte(nil), mem[o:o+n]...)
			if op == 0xf3 {
				return out, nil
			}
			why := "it said no"
			if len(out) >= 68 && string(out[:4]) == "\x08\xc3\x79\xa0" {
				if l, ok := wordOf(out[36:68]).small(); ok && int(l) <= len(out)-68 {
					why = string(out[68 : 68+l])
				}
			} else if len(out) == 36 && string(out[:4]) == "\x4e\x48\x7b\x71" {
				why = fmt.Sprintf("panic %#x", out[35])
			}
			m.lastErr = why
			return out, fmt.Errorf("%w: %s", errEVM, why)
		case 0xfe:
			return fail("invalid")
		default:
			panic(fmt.Sprintf("the small machine doesn't know instruction %#x at %d", op, pc))
		}
	}
}

func (w u256) bytesOf() []byte { b := w.bytes(); return b[:] }
