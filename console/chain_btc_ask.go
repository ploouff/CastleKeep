package main

// Asking a Bitcoin or Litecoin node (btcd, ltcd): JSON-RPC over HTTP, one
// request per question. btcd's own library for it brings a websocket client,
// a proxy client and all of Go's web servers along, which made the browser
// wallet a lot bigger; the programs use these few questions.
//
// A question that got no answer at all is asked again a few times, for about
// three seconds in all. Any answer counts, also a gateway's word that its node
// is down: a page that asks twenty things must not wait three seconds for
// each. An answer that says no is a *btcjson.RPCError.

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"

	http "castlekeep-console/nethttp"
)

const btcTries = 4

var (
	btcTryAgain = 500 * time.Millisecond // after the first try; then twice that, and so on
	btcClient   = &http.Client{Timeout: 60 * time.Second}
	btcAuth     = "Basic " + base64.StdEncoding.EncodeToString([]byte("castlekeep:castlekeep")) // the nodes are on this computer, or behind the gateway (app_shared.go)
)

type btcRPC struct {
	url  string
	n    atomic.Uint64
	kept *btcKept     // a public network's answers, kept for a moment (chain_btc_keep.go)
	here *practiceBTC // the chain is in this program (chain_btc_practice.go)
}

// newBTCRPC asks the node at an address: host:port (with a path behind it for
// a gateway), over HTTPS unless plain.
func newBTCRPC(at string, plain bool) *btcRPC {
	if plain {
		return &btcRPC{url: "http://" + at}
	}
	return &btcRPC{url: "https://" + at}
}

// RawRequest asks one question and gives the answer as it came.
func (c *btcRPC) RawRequest(method string, params []json.RawMessage) (json.RawMessage, error) {
	if params == nil {
		params = []json.RawMessage{}
	}
	if c.here != nil {
		return c.here.answer(method, params)
	}
	if c.kept != nil {
		if _, reads := btcKeeps[method]; !reads {
			defer c.forget() // (a transaction was sent)
		} else if res, err, ok := c.kept.ask(c, method, params); ok {
			return res, err
		}
	}
	ask, err := json.Marshal(btcAsk{"1.0", method, params, c.n.Add(1)})
	if err != nil {
		return nil, err
	}
	for try := 1; ; try++ {
		out, err := c.once(ask)
		var none noAnswer
		if !errors.As(err, &none) || try == btcTries {
			return out, err
		}
		time.Sleep(btcTryAgain * time.Duration(try))
	}
}

// noAnswer: the question didn't get through.
type noAnswer struct{ error }

func (e noAnswer) Unwrap() error { return e.error }

// post sends the node (or its gateway) a question, or many at once.
func (c *btcRPC) post(body []byte) (*http.Response, error) {
	r, err := http.NewRequest(http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", btcAuth)
	resp, err := btcClient.Do(r)
	if err != nil {
		return nil, noAnswer{err}
	}
	return resp, nil
}

func (c *btcRPC) once(ask []byte) (json.RawMessage, error) {
	resp, err := c.post(ask)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("the node's answer broke off: %w", err)
	}
	var a struct {
		Result json.RawMessage   `json:"result"`
		Error  *btcjson.RPCError `json:"error"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, fmt.Errorf("status code: %d, response: %q", resp.StatusCode, b)
	}
	if a.Error != nil {
		return nil, a.Error
	}
	if a.Result == nil {
		return nil, fmt.Errorf("status code: %d, no answer in it: %q", resp.StatusCode, b)
	}
	return a.Result, nil
}

func (c *btcRPC) ask(out any, method string, params ...any) error {
	raw := make([]json.RawMessage, len(params))
	for i, p := range params {
		b, err := json.Marshal(p)
		if err != nil {
			return err
		}
		raw[i] = b
	}
	res, err := c.RawRequest(method, raw)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(res, out)
}

func (c *btcRPC) hash(method string, params ...any) (*chainhash.Hash, error) {
	var s string
	if err := c.ask(&s, method, params...); err != nil {
		return nil, err
	}
	return chainhash.NewHashFromStr(s)
}

// read asks for something the node gives as hex.
func (c *btcRPC) read(into interface{ Deserialize(io.Reader) error }, method string, params ...any) error {
	var s string
	if err := c.ask(&s, method, params...); err != nil {
		return err
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return err
	}
	return into.Deserialize(bytes.NewReader(b))
}

func (c *btcRPC) GetBlockCount() (n int64, err error) { err = c.ask(&n, "getblockcount"); return }

func (c *btcRPC) GetBestBlockHash() (*chainhash.Hash, error) { return c.hash("getbestblockhash") }

func (c *btcRPC) GetBlockHash(height int64) (*chainhash.Hash, error) {
	return c.hash("getblockhash", height)
}

func (c *btcRPC) GetBlockHeader(h *chainhash.Hash) (*wire.BlockHeader, error) {
	var out wire.BlockHeader
	return &out, c.read(&out, "getblockheader", h.String(), false)
}

func (c *btcRPC) GetBlock(h *chainhash.Hash) (*wire.MsgBlock, error) {
	var out wire.MsgBlock
	return &out, c.read(&out, "getblock", h.String(), 0)
}

func (c *btcRPC) GetBlockVerboseTx(h *chainhash.Hash) (*btcjson.GetBlockVerboseTxResult, error) {
	var out btcjson.GetBlockVerboseTxResult
	return &out, c.ask(&out, "getblock", h.String(), 2)
}

// btcChainInfo is what the programs read in getblockchaininfo.
type btcChainInfo struct {
	Blocks        int32  `json:"blocks"`
	Headers       int32  `json:"headers"`
	BestBlockHash string `json:"bestblockhash"`
	Bip9SoftForks map[string]struct {
		Status string `json:"status"`
	} `json:"bip9_softforks"`
}

func (c *btcRPC) GetBlockChainInfo() (*btcChainInfo, error) {
	var out btcChainInfo
	return &out, c.ask(&out, "getblockchaininfo")
}

func (c *btcRPC) GetRawTransaction(id *chainhash.Hash) (*btcutil.Tx, error) {
	var tx wire.MsgTx
	if err := c.read(&tx, "getrawtransaction", id.String(), 0); err != nil {
		return nil, err
	}
	return btcutil.NewTx(&tx), nil
}

func (c *btcRPC) GetRawTransactionVerbose(id *chainhash.Hash) (*btcjson.TxRawResult, error) {
	var out btcjson.TxRawResult
	return &out, c.ask(&out, "getrawtransaction", id.String(), 1)
}

// GetTxOut is nil for an output that isn't there or is spent.
func (c *btcRPC) GetTxOut(id *chainhash.Hash, index uint32, waiting bool) (out *btcjson.GetTxOutResult, err error) {
	err = c.ask(&out, "gettxout", id.String(), index, waiting)
	return
}

func (c *btcRPC) GetRawMempool() ([]*chainhash.Hash, error) {
	var ids []string
	if err := c.ask(&ids, "getrawmempool", false); err != nil {
		return nil, err
	}
	out := make([]*chainhash.Hash, len(ids))
	for i, s := range ids {
		h, err := chainhash.NewHashFromStr(s)
		if err != nil {
			return nil, err
		}
		out[i] = h
	}
	return out, nil
}

func (c *btcRPC) GetRawMempoolVerbose() (out mempool, err error) {
	err = c.ask(&out, "getrawmempool", true)
	return
}

// SearchRawTransactions lists transactions that pay or spend from an address.
func (c *btcRPC) SearchRawTransactions(a btcutil.Address, skip, count int) ([]*wire.MsgTx, error) {
	var list []string
	if err := c.ask(&list, "searchrawtransactions", a.EncodeAddress(), 0, skip, count); err != nil {
		return nil, err
	}
	out := make([]*wire.MsgTx, len(list))
	for i, s := range list {
		b, err := hex.DecodeString(s)
		if err != nil {
			return nil, err
		}
		out[i] = new(wire.MsgTx)
		if err := out[i].Deserialize(bytes.NewReader(b)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *btcRPC) SendRawTransaction(tx *wire.MsgTx) (*chainhash.Hash, error) {
	return c.hash("sendrawtransaction", txHex(tx), true) // (true: any fee)
}

func (c *btcRPC) EstimateFee(blocks int64) (perKB float64, err error) {
	err = c.ask(&perKB, "estimatefee", blocks)
	return
}

// Generate mines blocks on a private test chain.
func (c *btcRPC) Generate(n uint32) error { return c.ask(nil, "generate", n) }
