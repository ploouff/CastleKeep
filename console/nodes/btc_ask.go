package nodes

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

	http "castlekeep-console/nethttp"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

const btcTries = 4

var (
	BTCTryAgain = 500 * time.Millisecond // after the first try; then twice that, and so on
	BTCClient   = &http.Client{Timeout: 60 * time.Second}
	btcAuth     = "Basic " + base64.StdEncoding.EncodeToString([]byte("castlekeep:castlekeep")) // the nodes are on this computer, or behind the gateway (exchange/shared.go)
)

type BTCRPC struct {
	URL  string
	n    atomic.Uint64
	Kept *BTCKept     // a public network's answers, kept for a moment (nodes/btc_keep.go)
	Here *PracticeBTC // the chain is in this program (nodes/btc_practice.go)
}

// NewBTCRPC asks the node at an address: host:port (with a path behind it for
// a gateway), over HTTPS unless plain.
func NewBTCRPC(at string, plain bool) *BTCRPC {
	if plain {
		return &BTCRPC{URL: "http://" + at}
	}
	return &BTCRPC{URL: "https://" + at}
}

// RawRequest asks one question and gives the answer as it came.
func (c *BTCRPC) RawRequest(method string, params []json.RawMessage) (json.RawMessage, error) {
	if params == nil {
		params = []json.RawMessage{}
	}
	if c.Here != nil {
		return c.Here.answer(method, params)
	}
	if c.Kept != nil {
		if _, reads := btcKeeps[method]; !reads {
			defer c.Forget() // (a transaction was sent)
		} else if res, err, ok := c.Kept.ask(c, method, params); ok {
			return res, err
		}
	}
	ask, err := json.Marshal(BTCAsk{"1.0", method, params, c.n.Add(1)})
	if err != nil {
		return nil, err
	}
	for try := 1; ; try++ {
		out, err := c.once(ask)
		var none noAnswer
		if !errors.As(err, &none) || try == btcTries {
			return out, err
		}
		time.Sleep(BTCTryAgain * time.Duration(try))
	}
}

// noAnswer: the question didn't get through.
type noAnswer struct{ error }

func (e noAnswer) Unwrap() error { return e.error }

// post sends the node (or its gateway) a question, or many at once.
func (c *BTCRPC) post(body []byte) (*http.Response, error) {
	r, err := http.NewRequest(http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", btcAuth)
	resp, err := BTCClient.Do(r)
	if err != nil {
		return nil, noAnswer{err}
	}
	return resp, nil
}

func (c *BTCRPC) once(ask []byte) (json.RawMessage, error) {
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

func (c *BTCRPC) ask(out any, method string, params ...any) error {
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

func (c *BTCRPC) hash(method string, params ...any) (*chainhash.Hash, error) {
	var s string
	if err := c.ask(&s, method, params...); err != nil {
		return nil, err
	}
	return chainhash.NewHashFromStr(s)
}

// read asks for something the node gives as hex.
func (c *BTCRPC) read(into interface{ Deserialize(io.Reader) error }, method string, params ...any) error {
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

func (c *BTCRPC) GetBlockCount() (n int64, err error) { err = c.ask(&n, "getblockcount"); return }

func (c *BTCRPC) GetBestBlockHash() (*chainhash.Hash, error) { return c.hash("getbestblockhash") }

func (c *BTCRPC) GetBlockHash(height int64) (*chainhash.Hash, error) {
	return c.hash("getblockhash", height)
}

func (c *BTCRPC) GetBlockHeader(h *chainhash.Hash) (*wire.BlockHeader, error) {
	var out wire.BlockHeader
	return &out, c.read(&out, "getblockheader", h.String(), false)
}

func (c *BTCRPC) GetBlock(h *chainhash.Hash) (*wire.MsgBlock, error) {
	var out wire.MsgBlock
	return &out, c.read(&out, "getblock", h.String(), 0)
}

func (c *BTCRPC) GetBlockVerboseTx(h *chainhash.Hash) (*btcjson.GetBlockVerboseTxResult, error) {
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

func (c *BTCRPC) GetBlockChainInfo() (*btcChainInfo, error) {
	var out btcChainInfo
	return &out, c.ask(&out, "getblockchaininfo")
}

func (c *BTCRPC) GetRawTransaction(id *chainhash.Hash) (*btcutil.Tx, error) {
	var tx wire.MsgTx
	if err := c.read(&tx, "getrawtransaction", id.String(), 0); err != nil {
		return nil, err
	}
	return btcutil.NewTx(&tx), nil
}

func (c *BTCRPC) GetRawTransactionVerbose(id *chainhash.Hash) (*btcjson.TxRawResult, error) {
	var out btcjson.TxRawResult
	return &out, c.ask(&out, "getrawtransaction", id.String(), 1)
}

// GetTxOut is nil for an output that isn't there or is spent.
func (c *BTCRPC) GetTxOut(id *chainhash.Hash, index uint32, waiting bool) (out *btcjson.GetTxOutResult, err error) {
	err = c.ask(&out, "gettxout", id.String(), index, waiting)
	return
}

func (c *BTCRPC) GetRawMempool() ([]*chainhash.Hash, error) {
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

func (c *BTCRPC) GetRawMempoolVerbose() (out Mempool, err error) {
	err = c.ask(&out, "getrawmempool", true)
	return
}

// SearchRawTransactions lists transactions that pay or spend from an address.
func (c *BTCRPC) SearchRawTransactions(a btcutil.Address, skip, count int) ([]*wire.MsgTx, error) {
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

func (c *BTCRPC) SendRawTransaction(tx *wire.MsgTx) (*chainhash.Hash, error) {
	return c.hash("sendrawtransaction", TxHex(tx), true) // (true: any fee)
}

func (c *BTCRPC) EstimateFee(blocks int64) (perKB float64, err error) {
	err = c.ask(&perKB, "estimatefee", blocks)
	return
}

// Generate mines blocks on a private test chain.
func (c *BTCRPC) Generate(n uint32) error { return c.ask(nil, "generate", n) }
