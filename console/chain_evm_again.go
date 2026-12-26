package main

// Sending again, for the EVM chains (Bitcoin and Litecoin: chain_btc_again.go).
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
)

// evmSent is a transaction signed here that isn't in a block yet.
type evmSent struct {
	hash, raw string
	nonce     uint64
	cost      *big.Int // the most it can take from the sender: what it pays plus its gas at the highest fee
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

func (o *outbox) keep(t *evmSent) {
	if o == nil || t == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, s := range o.sent {
		if s.hash == t.hash {
			return
		}
	}
	o.sent = append(o.sent, t)
	if n := len(o.sent) - sentMost; n > 0 {
		o.sent = append([]*evmSent(nil), o.sent[n:]...)
	}
}

func (o *outbox) drop(hash string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	var left []*evmSent
	for _, s := range o.sent {
		if s.hash != hash {
			left = append(left, s)
		}
	}
	o.sent = left
}

func (o *outbox) get(hash string) *evmSent {
	for _, s := range o.from(0) {
		if s.hash == hash {
			return s
		}
	}
	return nil
}

// waiting is from without the ones that were given up.
func (o *outbox) waiting(nonce uint64) (out []*evmSent) {
	for _, s := range o.from(nonce) {
		if s.gone.IsZero() {
			out = append(out, s)
		}
	}
	return out
}

// from lists what was sent with this number or a later one, in order.
func (o *outbox) from(nonce uint64) (out []*evmSent) {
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

// recs and load: the same list in a saved file.
func (o *outbox) recs() (out []string) {
	for _, s := range o.from(0) {
		raw := s.raw
		if !s.gone.IsZero() {
			raw = goneMark + raw
		}
		out = append(out, raw)
	}
	return out
}

func (e *EthEngine) sentLoad(raws []string) {
	if e.out == nil {
		return
	}
	e.out.mu.Lock()
	e.out.sent = nil
	e.out.mu.Unlock()
	for _, raw := range raws {
		if t := readSent(strings.TrimPrefix(raw, goneMark)); t != nil {
			if strings.HasPrefix(raw, goneMark) {
				t.gone = time.Now()
			}
			e.out.keep(t)
			e.look(t.hash, time.Unix(1, 0)) // the program may have stopped before sending it: looked for straight away
		}
	}
}

// readSent reads a signed transaction (sendSigned) back; nil if it isn't one.
func readSent(raw string) *evmSent {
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
	return &evmSent{hash: "0x" + hex.EncodeToString(keccak(b)), raw: raw, nonce: n(1).Uint64(), cost: cost.Add(cost, n(6)),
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

// nodeQuiet: the node didn't answer, so what was asked may have happened.
func nodeQuiet(err error) bool {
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
	s, err := e.callStr("eth_getTransactionCount", from, "pending")
	if err != nil {
		return 0, err
	}
	n := hexBig(s).Uint64()
	for _, t := range e.out.waiting(n) {
		if t.nonce != n {
			continue
		}
		_, err := e.callStr("eth_sendRawTransaction", t.raw)
		if nodeQuiet(err) {
			return 0, err
		}
		if knownAlready(err) {
			n++
		}
	}
	return n, nil
}

// inLine is how many transactions from an address the node knows that aren't
// in a block yet.
func (e *EthEngine) inLine(addr string) (int64, error) {
	if e.sol != nil {
		return 0, nil // (they don't wait for each other)
	}
	var n [2]int64
	for i, at := range []string{"latest", "pending"} {
		s, err := e.callStr("eth_getTransactionCount", addr, at)
		if err != nil {
			return 0, err
		}
		n[i] = hexBig(s).Int64()
	}
	return n[1] - n[0], nil
}

// errPromised: the coins are there, but an earlier transaction needs them.
var errPromised = userErr("An earlier transaction of yours is still waiting for a block and needs those coins. Try again once it's confirmed.")

// free is what an address can still spend: its balance, less what its own
// transactions that aren't in a block yet can take. A node only looks at the
// balance in the newest block (and Hardhat's stops making blocks for good if
// two waiting transactions together spend more than there is).
func (e *EthEngine) free(addr string) (*big.Int, error) {
	if e.sol != nil {
		return e.solFree(addr)
	}
	waiting, err := e.waitingFrom(addr)
	if err != nil {
		return nil, err
	}
	bal, err := e.balanceOf(addr)
	if err != nil {
		return nil, err
	}
	left := new(big.Int).Set(bal)
	for i, t := range waiting {
		if i == 0 || t.nonce != waiting[i-1].nonce { // (only one with each number can happen)
			left.Sub(left, t.cost)
		}
	}
	if left.Sign() < 0 {
		left.SetInt64(0)
	}
	return left, nil
}

// waitingFrom is what an address has sent that isn't in the newest block.
func (e *EthEngine) waitingFrom(addr string) ([]*evmSent, error) {
	if len(e.out.waiting(0)) == 0 {
		return nil, nil
	}
	s, err := e.callStr("eth_getTransactionCount", addr, "latest")
	if err != nil {
		return nil, err
	}
	return e.out.waiting(hexBig(s).Uint64()), nil
}

// look writes down when a transaction was last looked for.
func (e *EthEngine) look(hash string, at time.Time) {
	if e.looked == nil {
		e.looked = map[string]time.Time{}
	}
	e.looked[hash] = at
}

// lost looks for a transaction that isn't in a block yet, every
// sendAgainEvery. If the node doesn't know it, the same one is sent again.
// It's lost if another transaction took its number, if the address can't pay
// for it, or (public nodes drop some) if there's no copy of it: whoever needed
// it has to start over.
func (e *EthEngine) lost(hash string) bool {
	if hash == "" {
		return false
	}
	if e.sol != nil {
		return e.solLost(hash)
	}
	t := e.out.get(hash)
	if t != nil && !t.gone.IsZero() {
		return true
	}
	if t == nil && !e.public {
		return false
	}
	at, seen := e.looked[hash]
	if seen && time.Since(at) < sendAgainEvery {
		return false
	}
	e.look(hash, time.Now())
	if !seen {
		return false // just sent, or the program just started
	}
	if r, err := e.call("eth_getTransactionByHash", hash); err != nil || string(r) != "null" {
		if t != nil {
			t.missing = 0
		}
		return false
	}
	if t == nil {
		return true
	}
	s, err := e.callStr("eth_getTransactionCount", e.sender, "latest")
	if err != nil {
		return false
	}
	if n := hexBig(s).Uint64(); n <= t.nonce {
		t.missing = 0
		_, err := e.callStr("eth_sendRawTransaction", t.raw)
		if n < t.nonce || nodeQuiet(err) || knownAlready(err) {
			t.short = 0
			return false
		}
		// Refused, and it's this one's turn. If the address can't pay for it,
		// that can go on for ever.
		if bal, err := e.balanceOf(e.sender); err != nil || bal.Cmp(t.cost) >= 0 {
			t.short = 0
			return false
		}
		t.short++
		if e.public && t.short < 5 {
			return false
		}
		t.gone = time.Now()
		return true
	}
	// Its number was used, by it or by another one. A public node can be
	// behind the one that knew the count, so ask a few times before giving up.
	t.missing++
	if e.public && t.missing < 5 {
		return false
	}
	t.gone = time.Now()
	return true
}

// failed says whether a transaction this program sent didn't happen: refused
// when it was mined, or lost.
func (e *EthEngine) failed(hash string) bool {
	r := e.receipt(hash)
	return r == -1 || r == 0 && e.lost(hash)
}

// sendAgain looks at everything in the outbox, on every tick.
func (e *EthEngine) sendAgain() {
	for _, t := range e.out.from(0) {
		if !t.gone.IsZero() {
			if time.Since(t.gone) > time.Hour { // (kept a while for whoever still asks)
				e.out.drop(t.hash)
			}
			continue
		}
		if at, seen := e.looked[t.hash]; seen && time.Since(at) < sendAgainEvery {
			continue
		}
		if e.receipt(t.hash) == 0 { // (one in a block leaves the outbox)
			e.lost(t.hash)
		}
	}
}
