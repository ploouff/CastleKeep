//go:build !js

package main

// The practice Bitcoin chain (nodes/btc_practice.go) beside a real node.

import (
	"regexp"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// nodeChain is a real test node as a robChain.
type nodeChain struct {
	t    *testing.T
	e    *demo.UTXOEngine
	seen int64 // the last block read
	outs map[wire.OutPoint]*wire.TxOut
}

func newNodeChain(t *testing.T) *nodeChain {
	c := &nodeChain{t: t, e: engine(t, "btc").(*demo.UTXOEngine), outs: map[wire.OutPoint]*wire.TxOut{}}
	c.seen = c.Height()
	return c
}

func (c *nodeChain) must(err error) {
	if err != nil {
		c.t.Helper()
		c.t.Fatal(err)
	}
}

func (c *nodeChain) Height() int64 {
	h, err := c.e.RPC.GetBlockCount()
	c.must(err)
	return h
}

func (c *nodeChain) Mine(n int) { c.must(c.e.Mine(n)) }

func (c *nodeChain) Give(script []byte, sats int64) wire.OutPoint {
	op, err := c.e.Faucet(script, sats)
	c.must(err)
	c.Mine(1)
	return op
}

func (c *nodeChain) Holds(is func([]byte) bool) (sum int64) {
	for top := c.Height(); c.seen < top; {
		c.seen++
		hash, err := c.e.RPC.GetBlockHash(c.seen)
		c.must(err)
		b, err := c.e.RPC.GetBlock(hash)
		c.must(err)
		for _, tx := range b.Transactions {
			for _, in := range tx.TxIn {
				delete(c.outs, in.PreviousOutPoint)
			}
			for i, o := range tx.TxOut {
				c.outs[wire.OutPoint{Hash: tx.TxHash(), Index: uint32(i)}] = o
			}
		}
	}
	for _, o := range c.outs {
		if is(o.PkScript) {
			sum += o.Value
		}
	}
	return sum
}

// TestPracticeChainSame sends the same payments to btcd and to the practice
// chain. Both have to take the same ones, and refuse the rest for the same
// reason.
func TestPracticeChainSame(t *testing.T) {
	node := newNodeChain(t)
	practice := nodes.NewPracticeBTC(20)
	conn, err := nodes.DialChain(node.e.RPCAddr())
	if err != nil {
		t.Fatal(err)
	}
	here := nodes.NewBTCRPC(node.e.RPCAddr(), false)
	here.Here = practice
	real := practiceCases(t, node, conn.RPC)
	mine := practiceCases(t, practice, here)
	if len(real) != len(mine) || len(real) < 25 {
		t.Fatalf("%d answers from btcd, %d from the practice chain", len(real), len(mine))
	}
	taken := 0
	for i := range real {
		if real[i] != mine[i] {
			t.Errorf("btcd:     %s\npractice: %s", real[i], mine[i])
			continue
		}
		t.Log(real[i])
		if strings.HasSuffix(real[i], ": taken") {
			taken++
		}
	}
	if taken < 7 || len(real)-taken < 20 {
		t.Fatalf("%d payments taken, %d refused: the test doesn't try enough of both", taken, len(real)-taken)
	}
}

func practiceCases(t *testing.T, c robChain, rpc *nodes.BTCRPC) (said []string) {
	key := func() *btcec.PrivateKey {
		k, err := btcec.NewPrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	a, b, to := key(), key(), rules.WalletScript(key())
	build := func(sb *txscript.ScriptBuilder) []byte {
		s, err := sb.Script()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	two := txscript.NewBaseTapLeaf(build(txscript.NewScriptBuilder().AddData(basics.Xonly(a)).AddOp(txscript.OP_CHECKSIGVERIFY).AddData(basics.Xonly(b)).AddOp(txscript.OP_CHECKSIG)))
	late := txscript.NewBaseTapLeaf(build(txscript.NewScriptBuilder().AddInt64(5).AddOp(txscript.OP_CHECKSEQUENCEVERIFY).AddOp(txscript.OP_DROP).AddData(basics.Xonly(a)).AddOp(txscript.OP_CHECKSIG)))
	vault := rules.NewTapOutput(two, late)
	ws := build(txscript.NewScriptBuilder().AddData(a.PubKey().SerializeCompressed()).AddOp(txscript.OP_CHECKSIGVERIFY).AddData(b.PubKey().SerializeCompressed()).AddOp(txscript.OP_CHECKSIG))
	hidden := rules.P2wsh(ws)
	wallet := rules.WalletScript(a)
	short := build(txscript.NewScriptBuilder().AddOp(txscript.OP_0).AddData(btcutil.Hash160(a.PubKey().SerializeCompressed())))

	const has = 1_000_000
	ids := regexp.MustCompile(`[0-9a-f]{64}`)
	send := func(what string, tx *wire.MsgTx) {
		t.Helper()
		_, err := rpc.SendRawTransaction(tx)
		if err == nil {
			said = append(said, what+": taken")
			return
		}
		no, _, _ := strings.Cut(ids.ReplaceAllString(err.Error(), "#"), " (input witness ") // (btcd adds the scripts)
		_, no, _ = strings.Cut(no, ": ")                                                    // (its number for the kind of refusal)
		said = append(said, what+": "+no)
	}
	pay := func(op wire.OutPoint, sats int64, seq uint32) *wire.MsgTx {
		tx := wire.NewMsgTx(2)
		in := wire.NewTxIn(&op, nil, nil)
		in.Sequence = seq
		tx.AddTxIn(in)
		tx.AddTxOut(wire.NewTxOut(sats, to))
		return tx
	}
	const now = wire.MaxTxInSequenceNum
	leaf := func(tx *wire.MsgTx, l txscript.TapLeaf, keys ...*btcec.PrivateKey) *wire.MsgTx {
		tx.TxIn[0].Witness = nil
		for i := len(keys) - 1; i >= 0; i-- {
			tx.TxIn[0].Witness = append(tx.TxIn[0].Witness, demo.LeafSig(tx, has, vault, l, keys[i]))
		}
		tx.TxIn[0].Witness = append(tx.TxIn[0].Witness, l.Script, vault.ControlBlock(l))
		return tx
	}
	alone := func(tx *wire.MsgTx, k *btcec.PrivateKey, script []byte, sats int64) *wire.MsgTx { // the key path
		f := txscript.NewCannedPrevOutputFetcher(script, sats)
		w, err := txscript.TaprootWitnessSignature(tx, txscript.NewTxSigHashes(tx, f), 0, sats, script, txscript.SigHashDefault, k)
		if err != nil {
			t.Fatal(err)
		}
		tx.TxIn[0].Witness = w
		return tx
	}

	// Both signatures, or not.
	op := c.Give(vault.PkScript, has)
	tx := pay(op, has-1000, now)
	send("the same signature twice", leaf(tx, two, a, a))
	send("signatures the wrong way round", leaf(tx, two, b, a))
	send("one signature", leaf(tx, two, a))
	leaf(tx, two, a, b)
	changed := tx.Copy()
	changed.TxOut[0].Value--
	send("another amount than was signed", changed)
	bent := tx.Copy()
	bent.TxIn[0].Witness[1][5] ^= 1
	send("a bent signature", bent)
	extra := tx.Copy()
	extra.TxIn[0].Witness = append(wire.TxWitness{{1}}, extra.TxIn[0].Witness...)
	send("something left over", extra)
	send("both signatures", tx)
	send("the same payment again", tx)
	rival := pay(op, has-3000, now)
	send("its coin again, while it waits", leaf(rival, two, a, b))
	next := pay(wire.OutPoint{Hash: tx.TxHash()}, has-2000, now)
	send("on from a waiting payment, without a signature", next)
	c.Mine(1)
	send("the same payment, after its block", tx)
	send("its coin again, after its block", rival)

	// Amounts.
	op = c.Give(vault.PkScript, has)
	send("more than there is", leaf(pay(op, has+1, now), two, a, b))
	send("below nothing", leaf(pay(op, -5, now), two, a, b))
	none := pay(op, has, now)
	none.TxOut = nil
	send("to nobody", leaf(none, two, a, b))
	send("more than there will ever be", leaf(pay(op, 22_000_000*basics.Unit, now), two, a, b))
	twice := pay(op, has-1000, now)
	twice.AddTxIn(wire.NewTxIn(&op, nil, nil))
	send("a coin twice in one payment", leaf(twice, two, a, b))
	send("a coin that isn't there", leaf(pay(wire.OutPoint{Hash: op.Hash, Index: 7}, has-1000, now), two, a, b))

	// Waiting times. The coin is in the newest block; it may move alone in the
	// fifth after it.
	send("without saying it waited", leaf(pay(op, has-1000, now), late, a))
	send("said too little", leaf(pay(op, has-1000, 1), late, a))
	wait := leaf(pay(op, has-1000, 5), late, a)
	send("right away", wait)
	c.Mine(3)
	send("a block early", wait)
	c.Mine(1)
	send("the other key alone", leaf(pay(op, has-1000, 5), late, b))
	send("on time", wait)
	c.Mine(1)
	op = c.Give(wallet, has)
	locked := pay(op, has-1000, 0)
	locked.LockTime = uint32(c.Height() + 1)
	send("locked until later", alone(locked, a, wallet, has))
	locked.LockTime--
	send("locked until now", alone(locked, a, wallet, has))

	// Wallets' coins, and a payment on from one that's waiting.
	op = c.Give(wallet, has)
	send("somebody else's key", alone(pay(op, has-1000, now), b, wallet, has))
	first := pay(op, has-1000, now)
	first.TxOut[0].PkScript = wallet
	send("a wallet's own key", alone(first, a, wallet, has))
	send("on from a waiting payment", alone(pay(wire.OutPoint{Hash: first.TxHash()}, has-2000, now), a, wallet, has-1000))
	c.Mine(1)
	op = c.Give(short, has)
	old := func(k *btcec.PrivateKey) *wire.MsgTx {
		tx := pay(op, has-1000, now)
		f := txscript.NewCannedPrevOutputFetcher(short, has)
		w, err := txscript.WitnessSignature(tx, txscript.NewTxSigHashes(tx, f), 0, has, short, txscript.SigHashAll, k, true)
		if err != nil {
			t.Fatal(err)
		}
		tx.TxIn[0].Witness = w
		return tx
	}
	send("somebody else's older kind of key", old(b))
	send("the older kind of key", old(a))

	// Hidden keys: a script by its hash.
	op = c.Give(hidden, has)
	sign := func(tx *wire.MsgTx, k *btcec.PrivateKey) []byte {
		f := txscript.NewCannedPrevOutputFetcher(hidden, has)
		s, err := txscript.RawTxInWitnessSignature(tx, txscript.NewTxSigHashes(tx, f), 0, has, ws, txscript.SigHashAll, k)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	tx = pay(op, has-1000, now)
	tx.TxIn[0].Witness = wire.TxWitness{sign(tx, a), sign(tx, a), ws}
	send("hidden keys, the same signature twice", tx)
	tx.TxIn[0].Witness = wire.TxWitness{sign(tx, b), sign(tx, a), append([]byte{txscript.OP_NOP}, ws...)}
	send("hidden keys, another script", tx)
	tx.TxIn[0].Witness = wire.TxWitness{sign(tx, b), sign(tx, a), ws}
	send("hidden keys, both signatures", tx)
	c.Mine(1)
	return said
}
