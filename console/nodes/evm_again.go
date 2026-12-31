package nodes

// Sending again, for the EVM chains (Bitcoin and Litecoin: nodes/btc_again.go).
//
// Each program signs its own transactions, so it knows a transaction's hash
// before anyone else has seen it. It keeps the signed transaction (outbox),
// saves that together with what the transaction changes, and only then sends
// it. A program that stops in between, or whose node doesn't answer, still
// has the transaction and sends the same one again until it's in a block
// (that can't do anything twice).
//
// One the network won't take, because the address can't pay for it, is given
// up after a while: what needed it starts over, and the number goes to the next
// one, so it can't happen later either.

import (
	"encoding/hex"
	"errors"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"

	"castlekeep-console/basics"
)

// evmSent is a transaction signed here that isn't in a block yet.
type evmSent struct {
	Hash, Raw string
	nonce     uint64
	Cost      *big.Int // the most it can take from the sender: what it pays plus its gas at the highest fee
	to        string   // who it calls, and with what (empty on Solana)
	data      []byte
	missing   int       // looks in a row at which the node didn't know it, though its number was used
	short     int       // and at which the node refused it because the address can't pay for it
	gone      time.Time // given up: another transaction took its number, or the next one will
}

// outbox is what one address has sent and isn't in a block yet. The engines
// for the two contracts share one, since they send from the same address.
type outbox struct {
	mu   sync.Mutex
	sent []*evmSent
}

func (o *outbox) Keep(t *evmSent) {
	if o == nil || t == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, s := range o.sent {
		if s.Hash == t.Hash {
			return
		}
	}
	o.sent = append(o.sent, t)
	if n := len(o.sent) - sentMost; n > 0 {
		o.sent = append([]*evmSent(nil), o.sent[n:]...)
	}
}

func (o *outbox) Drop(hash string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	var left []*evmSent
	for _, s := range o.sent {
		if s.Hash != hash {
			left = append(left, s)
		}
	}
	o.sent = left
}

func (o *outbox) Get(hash string) *evmSent {
	for _, s := range o.From(0) {
		if s.Hash == hash {
			return s
		}
	}
	return nil
}

// waiting is from without the ones that were given up.
func (o *outbox) waiting(nonce uint64) (out []*evmSent) {
	for _, s := range o.From(nonce) {
		if s.gone.IsZero() {
			out = append(out, s)
		}
	}
	return out
}

// From lists what was sent with this number or a later one, in order.
func (o *outbox) From(nonce uint64) (out []*evmSent) {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, s := range o.sent {
		if s.nonce >= nonce {
			out = append(out, s)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].nonce < out[j].nonce })
	return out
}

// goneMark is in front of one that was given up, in a saved file.
const goneMark = "gone:"

// Recs and load: the same list in a saved file.
func (o *outbox) Recs() (out []string) {
	for _, s := range o.From(0) {
		raw := s.Raw
		if !s.gone.IsZero() {
			raw = goneMark + raw
		}
		out = append(out, raw)
	}
	return out
}

func (e *EthEngine) SentLoad(raws []string) {
	if e.Out == nil {
		return
	}
	e.Out.mu.Lock()
	e.Out.sent = nil
	e.Out.mu.Unlock()
	for _, raw := range raws {
		if t := ReadSent(strings.TrimPrefix(raw, goneMark)); t != nil {
			if strings.HasPrefix(raw, goneMark) {
				t.gone = time.Now()
			}
			e.Out.Keep(t)
			e.Look(t.Hash, time.Unix(1, 0)) // the program may have stopped before sending it: looked for straight away
		}
	}
}

// ReadSent reads a signed transaction (sendSigned) back; nil if it isn't one.
func ReadSent(raw string) *evmSent {
	if strings.HasPrefix(raw, "sol:") {
		return solSent(raw)
	}
	b := hexBytes(raw)
	if len(b) < 2 || b[0] != 2 {
		return nil
	}
	outer, _, ok := rlpRead(b[1:])
	if !ok {
		return nil
	}
	var f [][]byte
	for len(outer) > 0 {
		var it []byte
		if it, outer, ok = rlpRead(outer); !ok {
			return nil
		}
		f = append(f, it)
	}
	if len(f) != 12 {
		return nil
	}
	n := func(i int) *big.Int { return new(big.Int).SetBytes(f[i]) }
	cost := new(big.Int).Mul(n(3), n(4))
	return &evmSent{Hash: "0x" + hex.EncodeToString(Keccak(b)), Raw: raw, nonce: n(1).Uint64(), Cost: cost.Add(cost, n(6)),
		to: "0x" + hex.EncodeToString(f[5]), data: f[7]}
}

// rlpRead takes the first item off b: its content, and what follows it.
func rlpRead(b []byte) (item, rest []byte, ok bool) {
	if len(b) == 0 {
		return nil, nil, false
	}
	base := int(b[0])
	switch {
	case base < 0x80:
		return b[:1], b[1:], true
	case base >= 0xc0:
		base -= 0xc0
	default:
		base -= 0x80
	}
	b = b[1:]
	n := base
	if base >= 56 {
		k := base - 55
		if k > 4 || len(b) < k {
			return nil, nil, false
		}
		n = int(new(big.Int).SetBytes(b[:k]).Int64())
		b = b[k:]
	}
	if n < 0 || n > len(b) {
		return nil, nil, false
	}
	return b[:n], b[n:], true
}

// NodeQuiet: the node didn't answer, so what was asked may have happened.
func NodeQuiet(err error) bool {
	var quiet nodeErr
	return errors.As(err, &quiet)
}

// knownAlready: the node has this transaction (each kind of node has its own
// words for it).
func knownAlready(err error) bool {
	if err == nil {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "already known") || strings.Contains(s, "known transaction") || strings.Contains(s, "already imported") ||
		strings.Contains(s, "alreadyknown") || strings.Contains(s, "already in mempool") || strings.Contains(s, "already exists")
}

// nextNonce is the number for the next transaction from an address. What was
// sent before and hasn't reached the node goes first: otherwise the new one
// would take its number, and the earlier one could never happen.
func (e *EthEngine) nextNonce(from string) (uint64, error) {
	s, err := e.CallStr("eth_getTransactionCount", from, "pending")
	if err != nil {
		return 0, err
	}
	n := HexBig(s).Uint64()
	for _, t := range e.Out.waiting(n) {
		if t.nonce != n {
			continue
		}
		_, err := e.CallStr("eth_sendRawTransaction", t.Raw)
		if NodeQuiet(err) {
			return 0, err
		}
		if knownAlready(err) {
			n++
		}
	}
	return n, nil
}

// InLine is how many transactions from an address the node knows that aren't
// in a block yet.
func (e *EthEngine) InLine(addr string) (int64, error) {
	if e.Sol != nil {
		return 0, nil // (they don't wait for each other)
	}
	var n [2]int64
	for i, at := range []string{"latest", "pending"} {
		s, err := e.CallStr("eth_getTransactionCount", addr, at)
		if err != nil {
			return 0, err
		}
		n[i] = HexBig(s).Int64()
	}
	return n[1] - n[0], nil
}

// ErrPromised: the coins are there, but an earlier transaction needs them.
var ErrPromised = basics.UserErr("An earlier transaction of yours is still waiting for a block and needs those coins. Try again once it's confirmed.")

// Free is what an address can still spend: its balance, less what its own
// transactions that aren't in a block yet can take. A node only looks at the
// balance in the newest block (and Hardhat's stops making blocks for good if
// two waiting transactions together spend more than there is).
func (e *EthEngine) Free(addr string) (*big.Int, error) {
	if e.Sol != nil {
		return e.SolFree(addr)
	}
	waiting, err := e.waitingFrom(addr)
	if err != nil {
		return nil, err
	}
	bal, err := e.BalanceOf(addr)
	if err != nil {
		return nil, err
	}
	left := new(big.Int).Set(bal)
	for i, t := range waiting {
		if i == 0 || t.nonce != waiting[i-1].nonce { // (only one with each number can happen)
			left.Sub(left, t.Cost)
		}
	}
	if left.Sign() < 0 {
		left.SetInt64(0)
	}
	return left, nil
}

// waitingFrom is what an address has sent that isn't in the newest block.
func (e *EthEngine) waitingFrom(addr string) ([]*evmSent, error) {
	if len(e.Out.waiting(0)) == 0 {
		return nil, nil
	}
	s, err := e.CallStr("eth_getTransactionCount", addr, "latest")
	if err != nil {
		return nil, err
	}
	return e.Out.waiting(HexBig(s).Uint64()), nil
}

// Look writes down when a transaction was last looked for.
func (e *EthEngine) Look(hash string, at time.Time) {
	if e.looked == nil {
		e.looked = map[string]time.Time{}
	}
	e.looked[hash] = at
}

// Lost looks for a transaction that isn't in a block yet, every
// SendAgainEvery. If the node doesn't know it, the same one is sent again.
// It's lost if another transaction took its number, if the address can't pay
// for it, or (public nodes drop some) if there's no copy of it: whoever needed
// it has to start over.
func (e *EthEngine) Lost(hash string) bool {
	if hash == "" {
		return false
	}
	if e.Sol != nil {
		return e.solLost(hash)
	}
	t := e.Out.Get(hash)
	if t != nil && !t.gone.IsZero() {
		return true
	}
	if t == nil && !e.Public {
		return false
	}
	at, seen := e.looked[hash]
	if seen && time.Since(at) < SendAgainEvery {
		return false
	}
	e.Look(hash, time.Now())
	if !seen {
		return false // just sent, or the program just started
	}
	if r, err := e.Call("eth_getTransactionByHash", hash); err != nil || string(r) != "null" {
		if t != nil {
			t.missing = 0
		}
		return false
	}
	if t == nil {
		return true
	}
	s, err := e.CallStr("eth_getTransactionCount", e.Sender, "latest")
	if err != nil {
		return false
	}
	if n := HexBig(s).Uint64(); n <= t.nonce {
		t.missing = 0
		_, err := e.CallStr("eth_sendRawTransaction", t.Raw)
		if n < t.nonce || NodeQuiet(err) || knownAlready(err) {
			t.short = 0
			return false
		}
		// Refused, and it's this one's turn. If the address can't pay for it,
		// that can go on for ever.
		if bal, err := e.BalanceOf(e.Sender); err != nil || bal.Cmp(t.Cost) >= 0 {
			t.short = 0
			return false
		}
		t.short++
		if e.Public && t.short < 5 {
			return false
		}
		t.gone = time.Now()
		return true
	}
	// Its number was used, by it or by another one. A public node can be
	// behind the one that knew the count, so ask a few times before giving up.
	t.missing++
	if e.Public && t.missing < 5 {
		return false
	}
	t.gone = time.Now()
	return true
}

// Failed says whether a transaction this program sent didn't happen: refused
// when it was mined, or lost.
func (e *EthEngine) Failed(hash string) bool {
	r := e.Receipt(hash)
	return r == -1 || r == 0 && e.Lost(hash)
}

// SendAgain looks at everything in the outbox, on every tick.
func (e *EthEngine) SendAgain() {
	for _, t := range e.Out.From(0) {
		if !t.gone.IsZero() {
			if time.Since(t.gone) > time.Hour { // (kept a while for whoever still asks)
				e.Out.Drop(t.Hash)
			}
			continue
		}
		if at, seen := e.looked[t.Hash]; seen && time.Since(at) < SendAgainEvery {
			continue
		}
		if e.Receipt(t.Hash) == 0 { // (one in a block leaves the outbox)
			e.Lost(t.Hash)
		}
	}
}
