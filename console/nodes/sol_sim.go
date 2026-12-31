package nodes

// A small stand-in for a Solana chain, for trying Castlekeep on one computer.
//
// Solana's own test chain needs Linux and can't skip a day, so the chains
// program runs this instead. It answers the same questions as a Solana node
// (the ones nodes/sol.go asks), checks transactions and signatures the same
// way, and has the vault program's rules written out in Go. Nothing gets into
// a block until somebody mines one, as on the other local chains.
//
// It isn't Solana: only transfers, Ed25519 checks, the two vault programs and
// the little they need of Solana's token programs work (that part, and the
// dollar program's own steps, are in nodes/sol_sim_dollars.go). TestSolanaSame
// and TestSolanaSameDollars run the same random steps here and on the real
// programs (solana/programs) and want the same answers. On a public
// network the real program is used. Test networks only. Not audited.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	"castlekeep-console/basics"
	http "castlekeep-console/nethttp"

	"github.com/btcsuite/btcd/btcutil/base58"
)

const (
	solSigFee    = 5000 // lamports per signature
	SolBlocksOld = 150  // blocks a transaction stays good for
	solSlotMS    = 400
)

// SolSimProgram is where the stand-in has the vault program.
var SolSimProgram = SolAddr(sha256.Sum256([]byte("castlekeep vault program (local)")))

// solRent is the least an account with this much data has to hold.
func solRent(data int) uint64 { return uint64(128+data) * SolRentByte }

var SolRentByte uint64 = 6960 // (a test tries what Solana's test network asks)

type SimAcct struct {
	Lamports uint64
	Data     []byte `json:",omitempty"`
	Owner    SolAddr
}

type simDone struct {
	Slot uint64
	Err  json.RawMessage `json:",omitempty"`
}

type simBlock struct {
	Slot uint64
	Hash [32]byte
	Time int64
}

// SolSim is the chain. Everything but the lock is what's saved.
type SolSim struct {
	Mu     sync.Mutex          `json:"-"`
	Accts  map[string]*SimAcct // by address, in base58
	Blocks []simBlock          // the newest ones
	Height uint64
	Skew   int64 // seconds skipped so far
	Pool   [][]byte
	raws   map[string][]byte // transactions since it started, for getTransaction
	Done   map[string]simDone
	save   func(*SolSim) error
	Saw    func(map[string]*SimAcct) `json:"-"` // tests: told of every change
}

func NewSolSim() *SolSim {
	s := &SolSim{Accts: map[string]*SimAcct{}, Done: map[string]simDone{}}
	s.block(0)
	return s
}

func (s *SolSim) tip() simBlock { return s.Blocks[len(s.Blocks)-1] }

// block adds a block with everything that's waiting (s.mu held).
func (s *SolSim) block(secs int64) {
	s.Skew += secs
	b := simBlock{Slot: 1, Time: time.Now().Unix() + s.Skew}
	if len(s.Blocks) > 0 {
		last := s.tip()
		b.Time = max(b.Time, last.Time)
		b.Slot = last.Slot + 1 + uint64(b.Time-last.Time)*1000/solSlotMS
		b.Hash = sha256.Sum256(append(last.Hash[:], Le64(b.Slot, uint64(b.Time))...))
	} else {
		b.Hash = sha256.Sum256(Le64(uint64(time.Now().UnixNano())))
	}
	s.Height++
	pool := s.Pool
	s.Pool = nil
	for _, raw := range pool {
		tx, err := readSolTx(raw)
		if err != nil {
			continue
		}
		if _, done := s.Done[tx.id]; done || !s.fresh(tx.block) {
			continue // (too old: it just never happens, as on Solana)
		}
		got, why := s.run(s.Accts, tx, b)
		if got == nil {
			continue // it can't even pay its fee
		}
		s.Accts = got
		s.Done[tx.id] = simDone{b.Slot, why}
		if s.raws == nil || len(s.raws) >= 5000 {
			s.raws = map[string][]byte{}
		}
		s.raws[tx.id] = raw
		if s.Saw != nil {
			s.Saw(got)
		}
	}
	s.Blocks = append(s.Blocks, b)
	if n := len(s.Blocks); n > 2*SolBlocksOld {
		s.Blocks = append([]simBlock(nil), s.Blocks[n-SolBlocksOld-10:]...)
	}
}

func (s *SolSim) fresh(hash [32]byte) bool {
	for i := len(s.Blocks) - 1; i >= 0 && i >= len(s.Blocks)-SolBlocksOld; i-- {
		if s.Blocks[i].Hash == hash {
			return true
		}
	}
	return false
}

// Mine adds n blocks, the first one secs seconds later.
func (s *SolSim) Mine(n int, secs int64) error {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if n < 1 && secs > 0 {
		n = 1
	}
	for i := 0; i < n; i++ {
		s.block(secs)
		secs = 0
	}
	return s.keep()
}

func (s *SolSim) keep() error {
	if s.save == nil {
		return nil
	}
	return s.save(s)
}

// Give makes test coins out of nothing.
func (s *SolSim) Give(to SolAddr, lamports uint64) error {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	a := s.Accts[to.String()]
	if a == nil {
		a = &SimAcct{}
	}
	s.Accts[to.String()] = &SimAcct{a.Lamports + lamports, a.Data, a.Owner}
	return s.keep()
}

// ------------------------------------------------------------- transactions

// solTx is a transaction read back from its bytes.
type solTx struct {
	id      string
	sigs    [][]byte
	message []byte
	keys    []SolAddr
	signs   int
	writes  func(i int) bool
	block   [32]byte
	steps   []solTxStep
}

type solTxStep struct {
	program int
	accts   []int
	data    []byte
}

var errSolTx = errors.New("that isn't a Solana transaction")

// readSolTx reads a transaction and checks its signatures.
func readSolTx(raw []byte) (*solTx, error) {
	if len(raw) > solTxMost {
		return nil, errSolTx
	}
	b, bad := raw, false
	take := func(n int) []byte {
		if n < 0 || n > len(b) {
			bad = true
			return make([]byte, max(0, min(n, solTxMost)))
		}
		out := b[:n]
		b = b[n:]
		return out
	}
	count := func() (n int) {
		for shift := 0; shift < 21; shift += 7 {
			c := take(1)[0]
			n |= int(c&0x7f) << shift
			if c&0x80 == 0 {
				return n
			}
		}
		bad = true
		return 0
	}
	t := &solTx{}
	nsig := count()
	if bad || nsig < 1 || nsig > 12 {
		return nil, errSolTx
	}
	for i := 0; i < nsig; i++ {
		t.sigs = append(t.sigs, take(64))
	}
	t.message = b
	head := take(3)
	nkeys := count()
	if bad || head[0]&0x80 != 0 || nkeys > 64 {
		return nil, errSolTx
	}
	seen := map[SolAddr]bool{}
	for i := 0; i < nkeys; i++ {
		var a SolAddr
		copy(a[:], take(32))
		if seen[a] {
			return nil, errSolTx
		}
		seen[a] = true
		t.keys = append(t.keys, a)
	}
	copy(t.block[:], take(32))
	for i, n := 0, count(); i < n && !bad; i++ {
		s := solTxStep{program: int(take(1)[0])}
		for _, a := range take(count()) {
			s.accts = append(s.accts, int(a))
			bad = bad || int(a) >= nkeys
		}
		s.data = take(count())
		bad = bad || s.program >= nkeys || s.program == 0
		t.steps = append(t.steps, s)
	}
	t.signs = int(head[0])
	roSigned, roOther := int(head[1]), int(head[2])
	if bad || len(b) != 0 || t.signs != nsig || roSigned >= t.signs || t.signs+roOther > nkeys {
		return nil, errSolTx
	}
	t.writes = func(i int) bool {
		if i < t.signs {
			return i < t.signs-roSigned
		}
		return i < nkeys-roOther
	}
	for i, sig := range t.sigs {
		if !ed25519.Verify(t.keys[i][:], t.message, sig) {
			return nil, errors.New("Transaction signature verification failure")
		}
	}
	t.id = base58.Encode(t.sigs[0])
	return t, nil
}

func solErr(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func stepErr(i int, why any) json.RawMessage {
	return solErr(map[string]any{"InstructionError": []any{i, why}})
}

// run carries out a transaction on a copy of the accounts and returns the
// copy: with only the fee taken if a step was refused (why says which), nil if
// it can't be in a block at all.
func (s *SolSim) run(on map[string]*SimAcct, t *solTx, b simBlock) (got map[string]*SimAcct, why json.RawMessage) {
	sigs := len(t.sigs)
	for _, st := range t.steps {
		if t.keys[st.program] == solEd25519 && len(st.data) > 0 {
			sigs += int(st.data[0])
		}
	}
	fee := uint64(sigs) * solSigFee
	payer := on[t.keys[0].String()]
	if payer == nil || payer.Lamports < fee || len(payer.Data) > 0 || payer.Owner != SolSystem {
		return nil, solErr("InsufficientFundsForFee")
	}
	if left := payer.Lamports - fee; left > 0 && left < solRent(0) {
		return nil, solErr(map[string]any{"InsufficientFundsForRent": map[string]int{"account_index": 0}})
	}
	copyOf := func() map[string]*SimAcct {
		m := make(map[string]*SimAcct, len(on)+4)
		for k, a := range on {
			m[k] = a
		}
		p := *payer
		p.Lamports -= fee
		m[t.keys[0].String()] = &p
		return m
	}
	m := copyOf()
	r := &simRun{tx: t, block: b, at: map[int]*SimAcct{}}
	for i, k := range t.keys {
		a := &SimAcct{}
		if old := m[k.String()]; old != nil {
			*a = *old
			a.Data = append([]byte(nil), old.Data...)
		}
		r.at[i] = a
	}
	for i, st := range t.steps {
		if w := r.step(i, st); w != nil {
			return copyOf(), stepErr(i, w)
		}
	}
	for i, k := range t.keys {
		a := r.at[i]
		switch was := on[k.String()]; {
		case !t.writes(i):
		case a.Lamports == 0:
			delete(m, k.String())
		case a.Lamports < solRent(len(a.Data)) && (was == nil || was.Lamports != a.Lamports):
			return copyOf(), solErr(map[string]any{"InsufficientFundsForRent": map[string]int{"account_index": i}})
		default:
			m[k.String()] = a
		}
	}
	return m, nil
}

// simRun is one transaction being carried out.
type simRun struct {
	tx    *solTx
	block simBlock
	at    map[int]*SimAcct
}

type custom struct{ Custom int }

func (r *simRun) step(n int, st solTxStep) any {
	switch r.tx.keys[st.program] {
	case SolSystem:
		return r.transfer(st)
	case solEd25519:
		return r.ed25519(st.data)
	case SolSimProgram:
		return r.vault(n, st, false)
	case SolSimDollars:
		return r.vault(n, st, true)
	case SolToken:
		return r.token(st)
	case solAssociated:
		return r.account(st)
	}
	return "UnsupportedProgramId"
}

// transfer is the one thing the system program does here.
func (r *simRun) transfer(st solTxStep) any {
	if len(st.data) != 12 || binary.LittleEndian.Uint32(st.data) != 2 {
		return "InvalidInstructionData"
	}
	if len(st.accts) < 2 {
		return "NotEnoughAccountKeys"
	}
	return r.move(st.accts[0], st.accts[1], binary.LittleEndian.Uint64(st.data[4:]))
}

func (r *simRun) move(from, to int, lamports uint64) any {
	f, t := r.at[from], r.at[to]
	switch {
	case from >= r.tx.signs:
		return "MissingRequiredSignature"
	case len(f.Data) > 0 || f.Owner != SolSystem:
		return "InvalidArgument"
	case f.Lamports < lamports:
		return custom{1} // (the system program's own "not enough")
	case !r.tx.writes(from) || !r.tx.writes(to):
		return "ReadonlyLamportChange"
	}
	f.Lamports -= lamports
	t.Lamports += lamports
	return nil
}

// ed25519 checks the signatures a step lists. (Real Solana also takes ones
// kept in other steps; the vault program never does.)
func (r *simRun) ed25519(d []byte) any {
	if len(d) < 2 || len(d) < 2+14*int(d[0]) || d[0] == 0 && len(d) > 2 {
		return custom{3}
	}
	at := func(i int) int { return int(binary.LittleEndian.Uint16(d[i:])) }
	for i := 0; i < int(d[0]); i++ {
		h := 2 + 14*i
		sig, key, msg, n := at(h), at(h+4), at(h+8), at(h+10)
		if at(h+2) != 0xffff || at(h+6) != 0xffff || at(h+12) != 0xffff || sig+64 > len(d) || key+32 > len(d) || msg+n > len(d) {
			return custom{3}
		}
		if !ed25519.Verify(d[key:key+32], d[msg:msg+n], d[sig:sig+64]) {
			return custom{2}
		}
	}
	return nil
}

// ------------------------------------------ the vault programs' rules, in Go

// vault does one step of a vault program: the one for SOL, or the one for
// dollars. The order of the checks is the real program's, so a refusal has the
// same reason.
func (r *simRun) vault(n int, st solTxStep, usd bool) any {
	d := st.data
	if len(d) == 0 {
		return "InvalidInstructionData"
	}
	kind := d[0]
	d = d[1:]
	steps := []struct{ accts, data int }{{3, 56}, {3, 8}, {2, 16}, {2, 0}, {2, 16}, {1, 0}, {2, 0}, {2, 0}}
	program := SolProgram{SolSimProgram, usd}
	if usd {
		program.Addr = SolSimDollars
		steps = []struct{ accts, data int }{{7, 56}, {5, 8}, {2, 16}, {2, 0}, {2, 16}, {1, 0}, {5, 0}, {5, 0}, {4, 0}, {3, 8}}
	}
	if int(kind) >= len(steps) {
		return "InvalidInstructionData"
	}
	wants := steps[kind]
	if len(st.accts) < wants.accts {
		return "NotEnoughAccountKeys"
	}
	if len(d) != wants.data {
		return "InvalidInstructionData"
	}
	key := func(i int) SolAddr { return r.tx.keys[st.accts[i]] }
	signs := func(i int) bool { return st.accts[i] < r.tx.signs }
	num := func(i int) uint64 { return binary.LittleEndian.Uint64(d[i:]) }
	no := func(why int) any { return custom{why} }
	now := uint64(r.block.Time)

	if kind >= 8 {
		return r.dollar(program, st, kind, d)
	}
	if kind == 0 {
		var exch SolAddr
		copy(exch[:], d)
		id, delay, amount := num(32), num(40), num(48)
		user, a := key(0), r.at[st.accts[1]]
		switch {
		case !signs(0):
			return no(22)
		case amount == 0 && !usd:
			return no(1)
		case exch == SolAddr{} || exch == user:
			return no(2)
		case delay < 60:
			return no(3)
		case delay > 30*86400:
			return no(4)
		case key(1) != SolVaultAddr(program.Addr, user, exch, id):
			return no(5)
		case a.Owner != SolSystem || len(a.Data) != 0:
			return no(6)
		}
		if usd {
			return r.openDollars(program, st, &SolVault{USD: true, User: user, Exchange: exch, ID: id, Opened: r.block.Slot, Amount: amount, UserDep: amount, ExitDelay: delay})
		}
		need := solRent(basics.SolVaultLen) - min(a.Lamports, solRent(basics.SolVaultLen))
		if need+amount < amount {
			return "ArithmeticOverflow"
		}
		if e := r.move(st.accts[0], st.accts[1], need+amount); e != nil {
			return e
		}
		a.Owner = program.Addr
		a.Data = (&SolVault{User: user, Exchange: exch, ID: id, Opened: r.block.Slot, Amount: amount, UserDep: amount, ExitDelay: delay}).bytes()
		return nil
	}

	at := 0
	if kind == 1 || kind == 3 {
		at = 1
	}
	a, vaultAt := r.at[st.accts[at]], key(at)
	if a.Owner != program.Addr {
		return no(7)
	}
	v, err := ParseSolVault(a.Data)
	if err != nil {
		return no(7)
	}
	switch kind {
	case 1: // the exchange adds coins
		amount := num(0)
		switch {
		case !signs(0):
			return no(22)
		case key(0) != v.Exchange:
			return no(11)
		case amount == 0:
			return no(1)
		case v.Status != 0:
			return no(8)
		case v.ExitStart != 0:
			return no(9)
		case v.Amount+amount < amount:
			return "ArithmeticOverflow"
		}
		if usd {
			if e := r.takeDollars(program, st, amount); e != nil {
				return e
			}
		} else if e := r.move(st.accts[0], st.accts[1], amount); e != nil {
			return e
		}
		v.ExchDep += amount
		v.Amount += amount
	case 2: // settle
		nonce, user := num(0), num(8)
		switch {
		case v.Status != 0:
			return no(8)
		case v.ExitStart != 0:
			return no(9)
		case user > v.Amount:
			return no(16)
		case r.block.Slot <= v.Opened:
			return no(21)
		}
		if e := r.bothSigned(n, v, key(1), SolSettleMsg(vaultAt, v.Opened, nonce, user)); e != nil {
			return e
		}
		v.Status, v.Ended, v.Nonce, v.UserAmount = 1, now, nonce, user
	case 3: // ask to leave
		switch who := key(0); {
		case !signs(0):
			return no(22)
		case who != v.User && who != v.Exchange:
			return no(10)
		case v.Status != 0:
			return no(8)
		case v.ExitStart != 0:
			return no(9)
		}
		v.ExitStart = now
	case 4: // a state
		nonce, user := num(0), num(8)
		switch {
		case v.Status != 0:
			return no(8)
		case v.ExitStart == 0:
			return no(12)
		case now >= v.ExitStart+v.ExitDelay:
			return no(13)
		case v.HasState && nonce <= v.Nonce:
			return no(15)
		case user > v.Amount:
			return no(16)
		}
		if e := r.bothSigned(n, v, key(1), SolStateMsg(vaultAt, v.Opened, nonce, user)); e != nil {
			return e
		}
		v.HasState, v.Nonce, v.UserAmount = true, nonce, user
	case 5: // the window is over
		switch {
		case v.Status != 0:
			return no(8)
		case v.ExitStart == 0:
			return no(12)
		case now < v.ExitStart+v.ExitDelay:
			return no(14)
		}
		if !v.HasState {
			v.UserAmount = v.UserDep
		}
		v.Status, v.Ended = 2, now
	case 6: // pay one side
		if v.Status == 0 {
			return no(18)
		}
		amount, paid := v.UserAmount, &v.UserPaid
		if key(1) == v.Exchange {
			amount, paid = v.Amount-v.UserAmount, &v.ExchPaid
		} else if key(1) != v.User {
			return no(10)
		}
		if *paid {
			return no(19)
		}
		*paid = true
		if usd {
			if e := r.payDollars(program, st, amount); e != nil {
				return e
			}
		} else if e := r.payOut(st, amount); e != nil {
			return e
		}
	case 7: // the account goes
		switch {
		case v.Status == 0:
			return no(18)
		case key(1) != v.User:
			return no(5)
		case !v.UserPaid || !v.ExchPaid:
			return no(20)
		case now < v.Ended+v.ExitDelay:
			return no(21)
		}
		if usd {
			if e := r.closePurse(program, st); e != nil {
				return e
			}
		}
		if e := r.payOut(st, a.Lamports); e != nil {
			return e
		}
		a.Data, a.Owner = nil, SolSystem
		return nil
	}
	if !r.tx.writes(st.accts[at]) {
		return "ReadonlyDataModified"
	}
	a.Data = v.bytes()
	return nil
}

func (r *simRun) payOut(st solTxStep, lamports uint64) any {
	from, to := st.accts[0], st.accts[1]
	if r.at[from].Lamports < lamports {
		return "InsufficientFunds"
	}
	if lamports > 0 && (!r.tx.writes(from) || !r.tx.writes(to)) {
		return "ReadonlyLamportChange"
	}
	r.at[from].Lamports -= lamports
	r.at[to].Lamports += lamports
	return nil
}

// bothSigned: the step before has to be the Ed25519 check of exactly this
// message by both, laid out the way SolBothSigned does it.
func (r *simRun) bothSigned(n int, v *SolVault, list SolAddr, msg []byte) any {
	if list != solIxList {
		return "UnsupportedSysvar"
	}
	if n == 0 {
		return custom{17}
	}
	was := r.tx.steps[n-1]
	if r.tx.keys[was.program] != solEd25519 || len(was.data) != 222+len(msg) {
		return custom{17}
	}
	want := SolBothSigned(v.User, v.Exchange, was.data[94:158], was.data[158:222], msg).Data
	if !bytes.Equal(was.data, want) {
		return custom{17}
	}
	return nil
}

// bytes is a vault as the program keeps it (ParseSolVault the other way).
func (v *SolVault) bytes() []byte {
	flag := func(on bool, b byte) byte {
		if on {
			return b
		}
		return 0
	}
	tag := solTag
	if v.USD {
		tag = solTagUSD
	}
	d := append(append([]byte(tag), v.User[:]...), v.Exchange[:]...)
	d = append(d, Le64(v.ID, v.Opened, v.Amount, v.UserDep, v.ExchDep, v.ExitDelay, v.ExitStart, v.Ended, v.Nonce, v.UserAmount)...)
	return append(d, flag(v.HasState, 1), v.Status, flag(v.UserPaid, 1)|flag(v.ExchPaid, 2), 0)
}

// ----------------------------------------------------------- answering a node's questions

type simAsk struct {
	ID     json.RawMessage   `json:"id"`
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
}

func (s *SolSim) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var q simAsk
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || json.Unmarshal(b, &q) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	out := map[string]any{"jsonrpc": "2.0", "id": q.ID}
	s.Mu.Lock()
	got, err := s.answer(q)
	s.Mu.Unlock()
	var no *simRefused
	switch {
	case errors.As(err, &no):
		out["error"] = map[string]any{"code": -32002, "message": "Transaction simulation failed: " + string(no.why), "data": map[string]any{"err": no.why}}
	case err != nil:
		out["error"] = map[string]any{"code": -32602, "message": err.Error()}
	default:
		out["result"] = got
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

type simRefused struct{ why json.RawMessage }

func (e *simRefused) Error() string { return string(e.why) }

func (s *SolSim) answer(q simAsk) (any, error) {
	str := func(i int) (v string) {
		if i < len(q.Params) {
			json.Unmarshal(q.Params[i], &v)
		}
		return v
	}
	tip := s.tip()
	with := func(v any) any { return map[string]any{"context": map[string]uint64{"slot": tip.Slot}, "value": v} }
	acct := func(a *SimAcct) any {
		return map[string]any{"lamports": a.Lamports, "owner": a.Owner.String(), "executable": false, "rentEpoch": 0,
			"data": []string{base64.StdEncoding.EncodeToString(a.Data), "base64"}, "space": len(a.Data)}
	}
	switch q.Method {
	case "getHealth":
		return "ok", nil
	case "getVersion":
		return map[string]any{"solana-core": "castlekeep stand-in"}, nil
	case "getGenesisHash":
		return SolAddr(sha256.Sum256([]byte("castlekeep stand-in"))).String(), nil
	case "getSlot":
		return tip.Slot, nil
	case "getBlockHeight":
		return s.Height, nil
	case "getBlockTime":
		return tip.Time, nil
	case "getLatestBlockhash":
		return with(map[string]any{"blockhash": base58.Encode(tip.Hash[:]), "lastValidBlockHeight": s.Height + SolBlocksOld}), nil
	case "getMinimumBalanceForRentExemption":
		var n int
		if len(q.Params) == 0 || json.Unmarshal(q.Params[0], &n) != nil || n < 0 || n > 10<<20 {
			return nil, errors.New("Invalid params")
		}
		return solRent(n), nil
	case "getBalance", "getAccountInfo":
		at, err := ParseSolAddr(str(0))
		if err != nil {
			return nil, errors.New("Invalid param: Invalid")
		}
		a := s.Accts[at.String()]
		if at == solClockAt {
			a = &SimAcct{1, append(Le64(tip.Slot, 0, 0, 0), Le64(uint64(tip.Time))...), solSysvars}
		}
		if q.Method == "getBalance" {
			if a == nil {
				return with(0), nil
			}
			return with(a.Lamports), nil
		}
		if at == SolSimProgram || at == SolSimDollars {
			return with(map[string]any{"lamports": 1, "owner": "BPFLoaderUpgradeab1e11111111111111111111111", "executable": true, "data": []string{"", "base64"}}), nil
		}
		if a == nil {
			return with(nil), nil
		}
		return with(acct(a)), nil
	case "getProgramAccounts":
		return s.owned(str(0), q.Params)
	case "getSignatureStatuses":
		var ids []string
		if len(q.Params) == 0 || json.Unmarshal(q.Params[0], &ids) != nil {
			return nil, errors.New("Invalid params")
		}
		out := make([]any, len(ids))
		for i, id := range ids {
			if d, ok := s.Done[id]; ok {
				out[i] = map[string]any{"slot": d.Slot, "confirmations": nil, "err": d.Err, "confirmationStatus": "finalized"}
			}
		}
		return with(out), nil
	case "getTransaction":
		raw, ok := s.raws[str(0)]
		if !ok {
			return nil, nil
		}
		return map[string]any{"slot": s.Done[str(0)].Slot, "transaction": []string{base64.StdEncoding.EncodeToString(raw), "base64"}}, nil
	case "sendTransaction":
		raw, err := base64.StdEncoding.DecodeString(str(0))
		if err != nil {
			return nil, err
		}
		var how struct{ SkipPreflight bool }
		if len(q.Params) > 1 {
			json.Unmarshal(q.Params[1], &how)
		}
		return s.take(raw, how.SkipPreflight)
	}
	return nil, fmt.Errorf("Method not found: %s", q.Method)
}

// take checks a transaction the way a node does before passing it on: on top
// of what's already waiting. Unchecked, one that can't work still gets into a
// block, as a failed one that pays its fee.
func (s *SolSim) take(raw []byte, unchecked bool) (string, error) {
	t, err := readSolTx(raw)
	if err != nil {
		return "", err
	}
	if _, done := s.Done[t.id]; done {
		return "", &simRefused{solErr("AlreadyProcessed")}
	}
	if !s.fresh(t.block) {
		return "", &simRefused{solErr("BlockhashNotFound")}
	}
	next := s.tip()
	next.Slot++
	next.Time = max(next.Time, time.Now().Unix()+s.Skew)
	on := s.Accts
	for _, p := range s.Pool {
		if bytes.Equal(p, raw) {
			return t.id, nil // it's waiting already
		}
		if w, err := readSolTx(p); err == nil {
			if got, _ := s.run(on, w, next); got != nil {
				on = got
			}
		}
	}
	if got, why := s.run(on, t, next); why != nil && (got == nil || !unchecked) {
		return "", &simRefused{why}
	}
	s.Pool = append(s.Pool, raw)
	return t.id, s.keep()
}

// owned lists the program's accounts that match every memcmp filter.
func (s *SolSim) owned(program string, params []json.RawMessage) (any, error) {
	var opt struct {
		Filters []struct {
			DataSize *int
			Memcmp   *struct {
				Offset int
				Bytes  string
			}
		}
	}
	if len(params) > 1 && json.Unmarshal(params[1], &opt) != nil {
		return nil, errors.New("Invalid params")
	}
	out := []any{}
	var names []string
	for k := range s.Accts {
		names = append(names, k)
	}
	sort.Strings(names)
next:
	for _, k := range names {
		a := s.Accts[k]
		if a.Owner.String() != program {
			continue
		}
		for _, f := range opt.Filters {
			if f.DataSize != nil && len(a.Data) != *f.DataSize {
				continue next
			}
			if m := f.Memcmp; m != nil {
				want := base58.Decode(m.Bytes)
				if m.Offset < 0 || m.Offset+len(want) > len(a.Data) || !bytes.Equal(a.Data[m.Offset:m.Offset+len(want)], want) {
					continue next
				}
			}
		}
		out = append(out, map[string]any{"pubkey": k, "account": map[string]any{"lamports": a.Lamports, "owner": a.Owner.String(),
			"executable": false, "data": []string{base64.StdEncoding.EncodeToString(a.Data), "base64"}}})
	}
	return out, nil
}
