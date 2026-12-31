package nodes

// Chain access and the messages the separate exchange and wallet programs
// send each other. Both programs read the chain themselves through a node's
// RPC, so neither has to trust the other about what happened on it.

import (
	"bytes"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

// ------------------------------------------------------------------ chain

type ChainConn struct {
	RPC    *BTCRPC // nodes/btc_ask.go
	tagged string  // cached tag()
	fee    feeEst  // the last fee estimate (nodes/btc_fees.go)

	Sent     []*wire.MsgTx // sent by this program and not in a block yet; saved (nodes/btc_again.go)
	SentLook time.Time

	thereMu sync.Mutex
	gone    map[wire.OutPoint]bool // coins the node said aren't there when last asked (stillThere)
	Quiet   atomic.Int64           // questions the node didn't answer

	// During a round of the exchange or the watchtower (its lock held): what
	// the node said about transactions just before (nodes/look_ahead.go).
	Ahead map[chainhash.Hash]seenAnswer
}

// Heard counts the questions the node didn't answer, and passes err on.
func (c *ChainConn) Heard(err error) error {
	if err != nil && !saidNo(err) {
		c.Quiet.Add(1)
	}
	return err
}

// DialChain connects to a node's RPC: host:port for a node on this computer,
// or a web address (http:// or https://) for a shared server's gateway
// (exchange/shared.go), which passes on only the calls the programs need.
func DialChain(addr string) (*ChainConn, error) {
	host, plain := addr, true
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		u, err := url.Parse(addr)
		if err != nil {
			return nil, err
		}
		host, plain = u.Host+u.Path, u.Scheme == "http"
	}
	return &ChainConn{RPC: NewBTCRPC(host, plain)}, nil
}

func (c *ChainConn) Height() int64 { h, _ := c.RPC.GetBlockCount(); return h }

// Seen reports whether the node knows tx (in a block or the mempool), and
// how many confirmations it has.
func (c *ChainConn) Seen(txid chainhash.Hash) (confs int64, ok bool) {
	if a, asked := c.Ahead[txid]; asked {
		return a.confs, a.ok
	}
	return c.seenNow(txid)
}

func (c *ChainConn) seenNow(txid chainhash.Hash) (confs int64, ok bool) {
	r, err := c.RPC.GetRawTransactionVerbose(&txid)
	if c.Heard(err) != nil {
		return 0, false
	}
	return int64(r.Confirmations), true
}

// Unknown: the node says for certain that it doesn't have tx, in a block or
// waiting. (seen and isSeen also answer no when the node doesn't answer at
// all, so nothing final may be concluded from that.)
func (c *ChainConn) Unknown(tx *wire.MsgTx) bool { return c.UnknownID(tx.TxHash()) }

func (c *ChainConn) UnknownID(id chainhash.Hash) bool {
	_, err := c.RPC.GetRawTransactionVerbose(&id)
	var e *btcjson.RPCError
	return errors.As(err, &e) && e.Code == btcjson.ErrRPCNoTxInfo
}

func (c *ChainConn) Confs(tx *wire.MsgTx) int64 {
	if tx == nil {
		return 0
	}
	n, _ := c.Seen(tx.TxHash())
	return n
}

func (c *ChainConn) IsSeen(tx *wire.MsgTx) bool {
	if tx == nil {
		return false
	}
	_, ok := c.Seen(tx.TxHash())
	return ok
}

// Pays reports whether transaction output op is really there, with exactly
// this amount and script (spent since or not), as far as the node knows.
func (c *ChainConn) Pays(op wire.OutPoint, amt int64, script []byte) bool {
	tx, err := c.RPC.GetRawTransaction(&op.Hash)
	if c.Heard(err) != nil {
		return false
	}
	outs := tx.MsgTx().TxOut
	return int64(op.Index) < int64(len(outs)) && outs[op.Index].Value == amt && bytes.Equal(outs[op.Index].PkScript, script)
}

func (c *ChainConn) Unspent(op wire.OutPoint) (int64, bool) {
	r, err := c.RPC.GetTxOut(&op.Hash, op.Index, true)
	if c.Heard(err) != nil || r == nil {
		return 0, false
	}
	a, _ := btcutil.NewAmount(r.Value)
	return int64(a), true
}

// isGone notes what the node said about a coin. (thereMu held.)
func (c *ChainConn) isGone(op wire.OutPoint, gone bool) {
	if !gone {
		delete(c.gone, op)
		return
	}
	if c.gone == nil {
		c.gone = map[wire.OutPoint]bool{}
	}
	c.gone[op] = true
}

// stillThere is unspent for a coin the program keeps in its own list: if the
// node doesn't answer, what it said last counts (or the list, if it was never
// asked), so a coin doesn't seem gone for a moment (and "send everything"
// doesn't leave it behind).
func (c *ChainConn) stillThere(op wire.OutPoint) bool {
	r, err := c.RPC.GetTxOut(&op.Hash, op.Index, true)
	c.thereMu.Lock()
	defer c.thereMu.Unlock()
	if err != nil {
		return !c.gone[op]
	}
	c.isGone(op, r == nil)
	return r != nil
}

// ErrQuiet: the node didn't answer, so it isn't clear whether it has a
// transaction.
var ErrQuiet = errors.New("the node didn't answer")

// saidNo: the node answered, with an error. (Anything else is a line that
// broke, or a server in between that couldn't reach the node.)
func saidNo(err error) bool {
	var e *btcjson.RPCError
	return errors.As(err, &e)
}

// Send broadcasts tx. A refusal comes back as an error in plain words. If the
// node doesn't answer, it may have tx or not: that's ErrQuiet, and sendAgain
// sends tx until it's in a block, so whoever sent it must not take back what
// it noted about it.
func (c *ChainConn) Send(tx *wire.MsgTx) error {
	id := tx.TxHash()
	for try := 0; try < 2; try++ {
		_, err := c.RPC.SendRawTransaction(tx)
		if err == nil || saidNo(err) && (strings.Contains(err.Error(), "already have transaction") || strings.Contains(err.Error(), "transaction already exists")) {
			c.KeepSent(tx)
			return nil
		}
		if saidNo(err) {
			return basics.UserErr("Rejected by the node: %s", CleanNodeErr(err))
		}
		if _, err = c.RPC.GetRawTransactionVerbose(&id); err == nil {
			c.KeepSent(tx)
			return nil // only the answer got lost
		}
		if !saidNo(err) {
			break
		}
	}
	c.KeepSent(tx)
	return ErrQuiet
}

func TxHex(tx *wire.MsgTx) string {
	var b bytes.Buffer
	tx.Serialize(&b)
	return hex.EncodeToString(b.Bytes())
}

func ParseTxHex(s string) (*wire.MsgTx, error) {
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil, err
	}
	tx := wire.NewMsgTx(2)
	return tx, tx.Deserialize(bytes.NewReader(b))
}

var errNoVault = errors.New("no such vault")

// Tag tells one test chain from another (the hash of block 1), so a saved
// file isn't used on a chain that was started fresh.
func (c *ChainConn) Tag() string {
	if c.tagged == "" {
		if h, err := c.RPC.GetBlockHash(1); err == nil {
			c.tagged = h.String()
		}
	}
	return c.tagged
}

type UTXOConfig struct {
	Info         talk.ChainInfo
	NodePath     string
	NodeName     string // "btcd" or "ltcd"
	InstallHint  string
	Params       chaincfg.Params // used for address encoding only
	ExitDelay    int64           // blocks
	PenaltyDelay int64           // D2, blocks: how long the exchange waits for its share of a published state
	BlockMinutes float64
	DefaultPrice int64
	CheckForks   bool   // btcd reports soft-fork status; ltcd can't
	DataDir      string // keep the chain here between runs ("" = a temporary folder, removed on Stop)
	RPCPort      int    // fixed RPC port (0 = any free port)
	Network      string // "" for a private regtest chain, or "signet" (Bitcoin's public test network)
	AddrIndex    bool   // run the node with an address index (always on for signet)
}

type UTXO struct {
	Op     wire.OutPoint
	Amt    int64
	Script []byte // the address it pays (separate programs; nil in the one-program console)
}

func CleanNodeErr(err error) string {
	s := err.Error()
	switch {
	case strings.Contains(s, "sequence locks"):
		return "The exit timelock has not passed yet."
	case strings.Contains(s, "orphan") || strings.Contains(s, "already spent") || strings.Contains(s, "spent"):
		return "The coins this spends are already gone; another transaction spent them first."
	case strings.Contains(s, "failed to validate input"):
		return "Script check failed: a required signature or secret is missing or wrong."
	}
	if i := strings.Index(s, "TX rejected:"); i >= 0 {
		s = strings.TrimSpace(s[i+len("TX rejected:"):])
	}
	return s
}
