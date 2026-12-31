package nodes

// A practice Bitcoin chain in the program's own memory, for the page where a
// visitor plays the exchange and tries to rob a vault (app_rob.go). It runs in
// the visitor's browser, so it can't be a real node.
//
// It answers the questions the programs ask a node (nodes/btc_ask.go), and it
// checks a payment the way a node does: its coins must be there and unspent,
// nobody may get more than went in, waiting times must have passed, and every
// signature and script is checked by btcd's own code (txscript), under the
// rules nodes use for passing payments on. What it doesn't have is mining (a
// block comes when asked for), other nodes, and replacing a waiting payment. TestPracticeChainSame sends the
// same payments to btcd and here, and wants the same answers.
//
// Its coins exist nowhere else. Not audited.

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"castlekeep-console/basics"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

type PracticeBTC struct {
	Mu     sync.Mutex
	blocks []chainhash.Hash // by height
	coins  map[wire.OutPoint]practiceCoin
	Txs    map[chainhash.Hash]*PracticeTx
	Pool   []*wire.MsgTx                    // waiting for a block, oldest first
	Spent  map[wire.OutPoint]chainhash.Hash // coins that what's waiting spends
}

// practiceCoin is an output that no block has spent.
type practiceCoin struct {
	out    *wire.TxOut
	height int64
}

type PracticeTx struct {
	tx     *wire.MsgTx
	Height int64 // 0: waiting for a block
}

func NewPracticeBTC(height int) *PracticeBTC {
	p := &PracticeBTC{coins: map[wire.OutPoint]practiceCoin{}, Txs: map[chainhash.Hash]*PracticeTx{}, Spent: map[wire.OutPoint]chainhash.Hash{}}
	p.blocks = append(p.blocks, chainhash.Hash(basics.Random(32)))
	p.Mine(height)
	return p
}

func (p *PracticeBTC) Tip() int64 { return int64(len(p.blocks) - 1) }

func (p *PracticeBTC) Height() int64 {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	return p.Tip()
}

// Mine adds n blocks. The first has everything that's waiting.
func (p *PracticeBTC) Mine(n int) {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	for ; n > 0; n-- {
		last := p.blocks[len(p.blocks)-1]
		p.blocks = append(p.blocks, chainhash.Hash(sha256.Sum256(binary.BigEndian.AppendUint64(last[:], uint64(len(p.blocks))))))
		for _, tx := range p.Pool {
			id := tx.TxHash()
			p.Txs[id].Height = p.Tip()
			for _, in := range tx.TxIn {
				delete(p.coins, in.PreviousOutPoint)
				delete(p.Spent, in.PreviousOutPoint)
			}
			for i, o := range tx.TxOut {
				p.coins[wire.OutPoint{Hash: id, Index: uint32(i)}] = practiceCoin{o, p.Tip()}
			}
		}
		p.Pool = nil
	}
}

// Give makes a new coin, as a miner's reward would, in a block of its own.
func (p *PracticeBTC) Give(script []byte, sats int64) wire.OutPoint {
	p.Mu.Lock()
	tx := wire.NewMsgTx(2)
	salt := basics.Random(8)
	tx.AddTxIn(wire.NewTxIn(wire.NewOutPoint(&chainhash.Hash{}, wire.MaxPrevOutIndex), salt, nil))
	tx.AddTxOut(wire.NewTxOut(sats, script))
	p.Txs[tx.TxHash()] = &PracticeTx{tx: tx}
	p.Pool = append(p.Pool, tx)
	p.Mu.Unlock()
	p.Mine(1)
	return wire.OutPoint{Hash: tx.TxHash()}
}

// coin finds an output something may still spend: in a block, or of a payment
// that's waiting. (mu held.)
func (p *PracticeBTC) coin(op wire.OutPoint) (practiceCoin, bool) {
	if c, ok := p.coins[op]; ok {
		return c, true
	}
	if t := p.Txs[op.Hash]; t != nil && t.Height == 0 && int(op.Index) < len(t.tx.TxOut) {
		return practiceCoin{t.tx.TxOut[op.Index], p.Tip() + 1}, true
	}
	return practiceCoin{}, false
}

// Holds is how many sats unspent outputs with one of these scripts hold, in
// blocks.
func (p *PracticeBTC) Holds(is func(script []byte) bool) (sum int64) {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	for _, c := range p.coins {
		if is(c.out.PkScript) {
			sum += c.out.Value
		}
	}
	return sum
}

// Check is whether a node would take tx now. The error is why not. (mu held.)
func (p *PracticeBTC) Check(tx *wire.MsgTx) error {
	id, next := tx.TxHash(), p.Tip()+1
	if t := p.Txs[id]; t != nil && t.Height == 0 {
		return fmt.Errorf("already have transaction in mempool %v", id)
	} else if t != nil {
		return fmt.Errorf("transaction already exists in blockchain")
	}
	if len(tx.TxIn) == 0 || len(tx.TxOut) == 0 || tx.SerializeSizeStripped() < 65 {
		return fmt.Errorf("tx %v is too small", id)
	}
	var in, out int64
	prevs := map[wire.OutPoint]*wire.TxOut{}
	final := true
	for i, t := range tx.TxIn {
		op := t.PreviousOutPoint
		if _, twice := prevs[op]; twice {
			return fmt.Errorf("transaction contains duplicate inputs")
		}
		c, ok := p.coin(op)
		if !ok {
			return fmt.Errorf("orphan transaction %v references outputs of unknown or fully-spent transaction %v", id, op.Hash)
		}
		if by, gone := p.Spent[op]; gone {
			return fmt.Errorf("output already spent in mempool: output=%v, tx=%v", op, by)
		}
		prevs[op] = c.out
		in += c.out.Value
		final = final && t.Sequence == wire.MaxTxInSequenceNum
		if tx.Version >= 2 && t.Sequence&wire.SequenceLockTimeDisabled == 0 {
			if t.Sequence&wire.SequenceLockTimeIsSeconds != 0 {
				return fmt.Errorf("input %d waits for a time, which the practice chain doesn't know", i)
			}
			if c.height+int64(t.Sequence&wire.SequenceLockTimeMask) > next {
				return fmt.Errorf("transaction's sequence locks on inputs not met")
			}
		}
	}
	// (A lock time is a height, or, from half a billion on, a time.)
	if late := int64(tx.LockTime); !final && late != 0 && (late < txscript.LockTimeThreshold && late >= next || late >= txscript.LockTimeThreshold && late >= time.Now().Unix()) {
		return fmt.Errorf("transaction %v is not standard: transaction is not finalized", id)
	}
	for _, o := range tx.TxOut {
		if o.Value < 0 {
			return fmt.Errorf("transaction output has negative value of %d", o.Value)
		}
		if o.Value > btcutil.MaxSatoshi {
			return fmt.Errorf("transaction output value is higher than max allowed value: %v > %v ", o.Value, float64(btcutil.MaxSatoshi))
		}
		out += o.Value
	}
	if out > in {
		return fmt.Errorf("total value of all transaction inputs for transaction %v is %d which is less than the amount spent of %d", id, in, out)
	}
	if fee, least := in-out, Vsize(tx); fee < least {
		return fmt.Errorf("transaction %v has %d fees which is under the required amount of %d", id, fee, least)
	}
	fetch := txscript.NewMultiPrevOutFetcher(prevs)
	hashes := txscript.NewTxSigHashes(tx, fetch)
	for i, t := range tx.TxIn {
		c := prevs[t.PreviousOutPoint]
		vm, err := txscript.NewEngine(c.PkScript, tx, i, txscript.StandardVerifyFlags, nil, hashes, c.Value, fetch)
		if err == nil {
			err = vm.Execute()
		}
		if err != nil {
			return fmt.Errorf("failed to validate input %v:%d which references output %v - %v", id, i, t.PreviousOutPoint, err)
		}
	}
	return nil
}

// Send takes tx if it's good.
func (p *PracticeBTC) Send(tx *wire.MsgTx) error {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	if err := p.Check(tx); err != nil {
		return err
	}
	tx = tx.Copy()
	p.Txs[tx.TxHash()] = &PracticeTx{tx: tx}
	p.Pool = append(p.Pool, tx)
	for _, in := range tx.TxIn {
		p.Spent[in.PreviousOutPoint] = tx.TxHash()
	}
	return nil
}

// ----------------------------------------------------------- answering like a node

func nodeNo(code btcjson.RPCErrorCode, f string, a ...any) error {
	return &btcjson.RPCError{Code: code, Message: fmt.Sprintf(f, a...)}
}

// answer answers a program's question (BTCRPC.here).
func (p *PracticeBTC) answer(method string, params []json.RawMessage) (json.RawMessage, error) {
	res, err := p.said(method, params)
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

func (p *PracticeBTC) said(method string, params []json.RawMessage) (any, error) {
	var text string
	var n int64
	arg := func(i int, into any) error {
		if i >= len(params) || json.Unmarshal(params[i], into) != nil {
			return nodeNo(btcjson.ErrRPCInvalidParameter, "%s: bad question", method)
		}
		return nil
	}
	switch method {
	case "getblockcount":
		return p.Height(), nil
	case "getbestblockhash":
		p.Mu.Lock()
		defer p.Mu.Unlock()
		return p.blocks[p.Tip()].String(), nil
	case "getblockhash":
		if err := arg(0, &n); err != nil {
			return nil, err
		}
		p.Mu.Lock()
		defer p.Mu.Unlock()
		if n < 0 || n > p.Tip() {
			return nil, nodeNo(btcjson.ErrRPCOutOfRange, "Block number out of range")
		}
		return p.blocks[n].String(), nil
	case "getrawtransaction", "gettxout":
		if err := arg(0, &text); err != nil {
			return nil, err
		}
		id, err := chainhash.NewHashFromStr(text)
		if err != nil {
			return nil, nodeNo(btcjson.ErrRPCDecodeHexString, "%v", err)
		}
		if err := arg(1, &n); err != nil {
			return nil, err
		}
		p.Mu.Lock()
		defer p.Mu.Unlock()
		if method == "gettxout" {
			return p.txOut(wire.OutPoint{Hash: *id, Index: uint32(n)}), nil
		}
		t := p.Txs[*id]
		if t == nil {
			return nil, nodeNo(btcjson.ErrRPCNoTxInfo, "No information available about transaction %v", id)
		}
		if n == 0 {
			return TxHex(t.tx), nil
		}
		out := btcjson.TxRawResult{Hex: TxHex(t.tx), Txid: id.String()}
		if t.Height > 0 {
			out.BlockHash, out.Confirmations = p.blocks[t.Height].String(), uint64(p.Tip()-t.Height+1)
		}
		return out, nil
	case "sendrawtransaction":
		if err := arg(0, &text); err != nil {
			return nil, err
		}
		b, err := hex.DecodeString(text)
		tx := wire.NewMsgTx(2)
		if err == nil {
			err = tx.Deserialize(bytes.NewReader(b))
		}
		if err != nil {
			return nil, nodeNo(btcjson.ErrRPCDeserialization, "TX decode failed: %v", err)
		}
		if err := p.Send(tx); err != nil {
			return nil, nodeNo(btcjson.ErrRPCTxRejected, "TX rejected: %v", err)
		}
		return tx.TxHash().String(), nil
	case "getrawmempool":
		p.Mu.Lock()
		defer p.Mu.Unlock()
		if len(params) > 0 && string(params[0]) == "true" {
			all := Mempool{}
			for _, tx := range p.Pool {
				all[tx.TxHash().String()] = btcjson.GetRawMempoolVerboseResult{Vsize: int32(Vsize(tx)), Fee: btcutil.Amount(p.feeOf(tx)).ToBTC()}
			}
			return all, nil
		}
		ids := []string{}
		for _, tx := range p.Pool {
			ids = append(ids, tx.TxHash().String())
		}
		return ids, nil
	case "estimatefee":
		return nil, nodeNo(btcjson.ErrRPCInternal.Code, "no estimate")
	}
	return nil, nodeNo(btcjson.ErrRPCMethodNotFound.Code, "The practice chain doesn't answer %s", strings.ToLower(method))
}

// txOut is what a node says about one output: nothing once a block spent it.
// (As btcd: what's only waiting doesn't count as spending it.) (mu held.)
func (p *PracticeBTC) txOut(op wire.OutPoint) *btcjson.GetTxOutResult {
	c, ok := p.coin(op)
	if !ok {
		return nil
	}
	return &btcjson.GetTxOutResult{BestBlock: p.blocks[p.Tip()].String(), Confirmations: p.Tip() - c.height + 1,
		Value: btcutil.Amount(c.out.Value).ToBTC(), ScriptPubKey: btcjson.ScriptPubKeyResult{Hex: hex.EncodeToString(c.out.PkScript)}}
}

// FeeOf is the fee a waiting payment pays. (mu held.)
func (p *PracticeBTC) feeOf(tx *wire.MsgTx) (fee int64) {
	for _, in := range tx.TxIn {
		if t := p.Txs[in.PreviousOutPoint.Hash]; t != nil {
			fee += t.tx.TxOut[in.PreviousOutPoint.Index].Value
		}
	}
	for _, o := range tx.TxOut {
		fee -= o.Value
	}
	return max(fee, 0) // (a new coin comes from nowhere)
}
