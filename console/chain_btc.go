package main

// Chain access and the messages the separate exchange and wallet programs
// send each other. Both programs read the chain themselves through a node's
// RPC, so neither has to trust the other about what happened on it.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/rpcclient"
	"github.com/btcsuite/btcd/wire"
)

// ------------------------------------------------------------------ chain

type chainConn struct {
	rpc    *rpcclient.Client
	tagged string // cached tag()
	fee    feeEst // the last fee estimate (chain_btc_fees.go)

	sent     []*wire.MsgTx // sent by this program and not in a block yet; saved (chain_btc_again.go)
	sentLook time.Time

	thereMu sync.Mutex
	gone    map[wire.OutPoint]bool // coins the node said aren't there when last asked (stillThere)
	quiet   atomic.Int64           // questions the node didn't answer

	// During a round of the exchange or the watchtower (its lock held): what
	// the node said about transactions just before (app_look_ahead.go).
	ahead map[chainhash.Hash]seenAnswer
}

// heard counts the questions the node didn't answer, and passes err on.
func (c *chainConn) heard(err error) error {
	if err != nil && !saidNo(err) {
		c.quiet.Add(1)
	}
	return err
}

// dialChain connects to a node's RPC: host:port for a node on this computer,
// or a web address (http:// or https://) for a shared server's gateway
// (app_shared.go), which passes on only the calls the programs need.
func dialChain(addr string) (*chainConn, error) {
	host, plain := addr, true
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		u, err := url.Parse(addr)
		if err != nil {
			return nil, err
		}
		host, plain = u.Host+u.Path, u.Scheme == "http"
	}
	c, err := rpcclient.New(&rpcclient.ConnConfig{Host: host, User: "castlekeep", Pass: "castlekeep",
		HTTPPostMode: true, DisableTLS: plain}, nil)
	if err != nil {
		return nil, err
	}
	return &chainConn{rpc: c}, nil
}

func (c *chainConn) height() int64 { h, _ := c.rpc.GetBlockCount(); return h }

// seen reports whether the node knows tx (in a block or the mempool), and
// how many confirmations it has.
func (c *chainConn) seen(txid chainhash.Hash) (confs int64, ok bool) {
	if a, asked := c.ahead[txid]; asked {
		return a.confs, a.ok
	}
	return c.seenNow(txid)
}

func (c *chainConn) seenNow(txid chainhash.Hash) (confs int64, ok bool) {
	r, err := c.rpc.GetRawTransactionVerbose(&txid)
	if c.heard(err) != nil {
		return 0, false
	}
	return int64(r.Confirmations), true
}

// unknown: the node says for certain that it doesn't have tx, in a block or
// waiting. (seen and isSeen also answer no when the node doesn't answer at
// all, so nothing final may be concluded from that.)
func (c *chainConn) unknown(tx *wire.MsgTx) bool { return c.unknownID(tx.TxHash()) }

func (c *chainConn) unknownID(id chainhash.Hash) bool {
	_, err := c.rpc.GetRawTransactionVerbose(&id)
	var e *btcjson.RPCError
	return errors.As(err, &e) && e.Code == btcjson.ErrRPCNoTxInfo
}

func (c *chainConn) confs(tx *wire.MsgTx) int64 {
	if tx == nil {
		return 0
	}
	n, _ := c.seen(tx.TxHash())
	return n
}

func (c *chainConn) isSeen(tx *wire.MsgTx) bool {
	if tx == nil {
		return false
	}
	_, ok := c.seen(tx.TxHash())
	return ok
}

// pays reports whether transaction output op is really there, with exactly
// this amount and script (spent since or not), as far as the node knows.
func (c *chainConn) pays(op wire.OutPoint, amt int64, script []byte) bool {
	tx, err := c.rpc.GetRawTransaction(&op.Hash)
	if c.heard(err) != nil {
		return false
	}
	outs := tx.MsgTx().TxOut
	return int64(op.Index) < int64(len(outs)) && outs[op.Index].Value == amt && bytes.Equal(outs[op.Index].PkScript, script)
}

func (c *chainConn) unspent(op wire.OutPoint) (int64, bool) {
	r, err := c.rpc.GetTxOut(&op.Hash, op.Index, true)
	if c.heard(err) != nil || r == nil {
		return 0, false
	}
	a, _ := btcutil.NewAmount(r.Value)
	return int64(a), true
}

// isGone notes what the node said about a coin. (thereMu held.)
func (c *chainConn) isGone(op wire.OutPoint, gone bool) {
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
func (c *chainConn) stillThere(op wire.OutPoint) bool {
	r, err := c.rpc.GetTxOut(&op.Hash, op.Index, true)
	c.thereMu.Lock()
	defer c.thereMu.Unlock()
	if err != nil {
		return !c.gone[op]
	}
	c.isGone(op, r == nil)
	return r != nil
}

// errQuiet: the node didn't answer, so it isn't clear whether it has a
// transaction.
var errQuiet = errors.New("the node didn't answer")

// saidNo: the node answered, with an error. (Anything else is a line that
// broke, or a server in between that couldn't reach the node.)
func saidNo(err error) bool {
	var e *btcjson.RPCError
	return errors.As(err, &e)
}

// send broadcasts tx. A refusal comes back as an error in plain words. If the
// node doesn't answer, it may have tx or not: that's errQuiet, and sendAgain
// sends tx until it's in a block, so whoever sent it must not take back what
// it noted about it.
func (c *chainConn) send(tx *wire.MsgTx) error {
	id := tx.TxHash()
	for try := 0; try < 2; try++ {
		_, err := c.rpc.SendRawTransaction(tx, true)
		if err == nil || saidNo(err) && (strings.Contains(err.Error(), "already have transaction") || strings.Contains(err.Error(), "transaction already exists")) {
			c.keepSent(tx)
			return nil
		}
		if saidNo(err) {
			return userErr("Rejected by the node: %s", cleanNodeErr(err))
		}
		if _, err = c.rpc.GetRawTransactionVerbose(&id); err == nil {
			c.keepSent(tx)
			return nil // only the answer got lost
		}
		if !saidNo(err) {
			break
		}
	}
	c.keepSent(tx)
	return errQuiet
}

func txHex(tx *wire.MsgTx) string {
	var b bytes.Buffer
	tx.Serialize(&b)
	return hex.EncodeToString(b.Bytes())
}

func parseTxHex(s string) (*wire.MsgTx, error) {
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil, err
	}
	tx := wire.NewMsgTx(2)
	return tx, tx.Deserialize(bytes.NewReader(b))
}

// ------------------------------------------------------------------ messages
//
// Byte fields travel as base64 (Go's JSON default). Every signature is
// checked by the side that receives it before it is used or acted on.

// Opening a vault. The user only broadcasts the deposit after holding the
// exchange's signatures on the exit request, the pay-back and state #0.
type OpenKeysReq struct {
	Account, Chain   string
	UserPub, UserPay []byte
	// A hidden-key vault (vault_btc_hidden.go): the user's public key chain instead of
	// UserPub, and two more new addresses (exit request anchor, penalty sweep).
	Hidden                bool   `json:",omitempty"`
	UserChain             []byte `json:",omitempty"`
	UserAnchor, UserSweep []byte `json:",omitempty"`
	NoDust                bool   `json:",omitempty"` // the wallet knows OpenKeysResp.NoDust
}
type OpenKeysResp struct {
	VaultID          string
	ExchPub, ExchPay []byte
	Delay, D2        int64
	Anchors          bool   // the exit request has a small output for each side, to speed it up (chain_btc_fees.go)
	MuSig2           bool   // the vault output has both keys combined (MuSig2), so settling looks like a normal payment (vault_btc_musig.go)
	Hidden           bool   `json:",omitempty"` // a hidden-key vault: ExchChain instead of ExchPub
	ExchChain        []byte `json:",omitempty"`
	NoDust           bool   `json:",omitempty"` // a tiny share of the exchange goes to the user, so every state can be published (vaultDef.split)
}
type OpenStartReq struct {
	VaultID string
	Amt     int64
	FundOut wire.OutPoint
	UHash   []byte
}
type OpenStartResp struct {
	ExitSig, RefundSig, RHash, ExchSigU []byte
}
type OpenFinishReq struct {
	VaultID                      string
	ExitSig, RefundSig, UserSigE []byte
}

// An order. The exchange signs the user's copy of the new state first; the
// user then signs the exchange's copy and hands over its secret for the old
// state; the exchange answers with its own old secret.
type OrderReq struct {
	VaultID string
	Side    string
	Sats    int64
	UHash   []byte
	Fee     int64 `json:",omitempty"` // the rate the wallet agreed to (exchange_fee.go)
}
type StateOffer struct {
	Index              int
	Label              string
	UserSats, ExchSats int64
	RHash, ExchSigU    []byte
	Price              int64 `json:",omitempty"` // "Trade now": the price used (only for the wallet's chart)
}
type CommitReq struct {
	VaultID     string
	Index       int
	UserSigE    []byte
	USecretPrev []byte
}
type CommitResp struct {
	RSecretPrev []byte
	CashCents   int64
}

// DropReq gives up on an offer the wallet won't finish (vault_finish.go).
type DropReq struct {
	Chain, VaultID string
	USecret        []byte `json:",omitempty"` // Bitcoin/Litecoin: the wallet's secret for the offered state, so its copy of it is worthless
}

// Settling. On a MuSig2 vault (vault_btc_musig.go) the wallet sends a fresh public nonce
// and the exchange answers with its own and its partial signature; older
// vaults use the exchange's script-path signature (ExchSig).
type SettleReq struct {
	VaultID   string
	UserNonce []byte `json:",omitempty"`
}
type SettleResp struct {
	ExchSig                []byte
	ExchNonce, ExchPartial []byte `json:",omitempty"`
}

// Adding exchange coins (a splice). The old state's secrets are only swapped
// once the splice has confirmed (CapacityFinish): until then the old vault
// output could still be the one that ends up on the chain.
type CapacityReq struct {
	VaultID   string
	Sats      int64
	UHash     []byte
	UserNonce []byte `json:",omitempty"` // MuSig2 vaults: for the splice's key-path signature
	Proto     int    `json:",omitempty"` // safeProto (vault_finish.go)
}

// CapacityOffer has the exchange's signatures on everything that would follow
// the splice, but not the ones that send it: those it adds itself once the
// wallet has signed (CapacityCommitReq).
type CapacityOffer struct {
	SpliceTx                  string // without signatures
	Prevouts                  []spliceIn
	ExitSig, RefundSig, RHash []byte
	ExchSigU                  []byte
	State                     StateOffer
	SpliceNonce               []byte `json:",omitempty"` // MuSig2 vaults: the exchange's public nonce for the splice
}
type CapacityCommitReq struct {
	VaultID                                 string
	SpliceSig, ExitSig, RefundSig, UserSigE []byte
	SplicePartial                           []byte `json:",omitempty"` // MuSig2 vaults, instead of SpliceSig
}
type CapacityFinishReq struct {
	VaultID     string
	USecretPrev []byte
}

type CashReq struct{ Account string }
type CashResp struct {
	CashCents int64
	Seq       int64 // how many times the cash has changed (exchange_reserves.go)
	Added     int64 `json:",omitempty"` // /v1/cash: how much was added
	Hold      int64 `json:",omitempty"` // what the account's orders and unfinished buys set aside
}

type AdminReq struct {
	Chain, Mode string
	Price       int64 // millionths of a dollar per coin (base_price.go); 0 = unchanged
}

// ------------------------------------------------------------------ http helpers

type apiErr struct{ Error string }

// bodyMost is the largest request a program reads: room for a wallet's backup
// (backupMax, in base64). The exchange has its own, lower limit (app_limits.go).
const bodyMost = 3 << 20

// handle wraps fn as a JSON POST endpoint. Errors made with userErr are
// shown to the other side as they are.
func handle[Req, Resp any](fn func(Req) (Resp, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// (The whole request must be good, up to its end: authedH reads it the
		// same way, and may not have checked what only this finds in it.)
		var req Req
		body, err := io.ReadAll(io.LimitReader(r.Body, bodyMost))
		if err == nil {
			err = json.Unmarshal(body, &req)
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, "Bad request: "+err.Error())
			return
		}
		resp, err := fn(req)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			code := http.StatusBadRequest
			if _, ok := err.(limitErr); ok { // app_limits.go
				code = http.StatusTooManyRequests
			} else if down := downErr(""); errors.As(err, &down) { // app_look_ahead.go
				code = http.StatusInternalServerError
			}
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(apiErr{err.Error()})
			return
		}
		json.NewEncoder(w).Encode(resp)
	}
}

var httpClient = &http.Client{Timeout: 30 * time.Second}

// call posts req to the exchange and decodes the answer into resp.
func call(base, path string, req, resp any) error {
	return callAs("the exchange", httpClient, base, path, req, resp)
}

// callAs is call for any of the programs; who names it in error messages.
func callAs(who string, client *http.Client, base, path string, req, resp any) error {
	return callHeaders(who, client, base, path, req, resp, nil)
}

// callHeaders is callAs with extra headers made from the request (the
// wallet's signature on a shared exchange, app_shared.go).
func callHeaders(who string, client *http.Client, base, path string, req, resp any, headers func(path string, body []byte) map[string]string) error {
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	hr, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	hr.Header.Set("Content-Type", "application/json")
	if headers != nil {
		for k, v := range headers(path, b) {
			hr.Header.Set(k, v)
		}
	}
	r, err := client.Do(hr)
	if err != nil {
		return lostErr{userErr("Couldn't reach %s: %v", who, err)}
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		var e apiErr
		json.NewDecoder(r.Body).Decode(&e)
		if e.Error == "" && r.StatusCode >= http.StatusBadGateway && r.StatusCode <= http.StatusGatewayTimeout {
			// Only the web server in front of it is there (while it's being updated, say).
			return saidErr{r.StatusCode, userErr("Couldn't reach %s: %s", who, r.Status)}
		}
		if e.Error == "" {
			e.Error = r.Status
		}
		return saidErr{r.StatusCode, userErr("%s said: %s", strings.ToUpper(who[:1])+who[1:], e.Error)}
	}
	if resp == nil {
		return nil
	}
	if err := json.NewDecoder(r.Body).Decode(resp); err != nil {
		return lostErr{fmt.Errorf("couldn't read %s's answer: %w", who, err)}
	}
	return nil
}

var errNoVault = errors.New("no such vault")

type empty struct{}

// tag tells one test chain from another (the hash of block 1), so a saved
// file isn't used on a chain that was started fresh.
func (c *chainConn) tag() string {
	if c.tagged == "" {
		if h, err := c.rpc.GetBlockHash(1); err == nil {
			c.tagged = h.String()
		}
	}
	return c.tagged
}
