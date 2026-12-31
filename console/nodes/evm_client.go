package nodes

// EthEngine is a program's side of one EVM chain or Solana (nodes/sol_engine.go):
// it asks the node, sends transactions, and knows how the vault contracts are
// called and what their signatures are over. Whether a signature is good is
// decided in rules/evm.go. The chains program also starts the test node with it.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/contract"
	http "castlekeep-console/nethttp"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	secpecdsa "github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"
)

var CastleVaultBin = contract.Vault

// What a signature is for: a state, or settling at once. The contract tells
// them apart, so a trade's signature can never close a vault early.
const (
	ForState  = "castlekeep-state"
	ForSettle = "castlekeep-settle"
)

type EthConfig struct {
	Info         talk.ChainInfo
	AnvilPath    string // start this Anvil if it exists
	HardhatDir   string // or start a Hardhat node from this folder (it has node_modules\hardhat)
	ChainID      int64  // chain ID for a node started here (0: the node's default)
	RPCURL       string // or connect to an already-running node
	InstallHint  string
	ExitDelay    int64 // seconds
	DefaultPrice int64
	Contract     string // reuse this deployed contract if it is still on the node
	PQ           bool   // also put CastleVaultPQ on the node (the separate programs; nodes/evm_quantum.go)
	PQContract   string // reuse this deployed CastleVaultPQ2 if it is still on the node
	OldContract  string // and the versions before them, for the vaults there (nodes/evm_versions.go)
	OldPQ        string
	USDContract  string // Ethereum: and this CastleVaultUSD (it comes with PQ too)
}

type EthEngine struct {
	Cfg EthConfig
	Mu  sync.Mutex

	keysMu sync.Mutex
	keys   map[string]keyLook // keyShown's answers by address

	Available   bool
	Unavailable string
	Ready       bool
	Progress    string
	InitErr     string

	node      *exec.Cmd
	URL       string
	SignLocal bool // sign transactions here and send them raw (nodes/evm_sign.go)
	Public    bool // a public test network: reads are cached briefly (nodes/evm_public.go)
	Cache     rpcCache
	shared    *rpcCache            // another engine's cache on the same node, used instead (reads)
	Sol       *solBack             // it's on Solana (nodes/sol_engine.go)
	Older     *EthEngine           // the contract before this one, where older vaults are (nodes/evm_versions.go)
	bin       string               // the code of this engine's contract, if it isn't the usual (vaultBin)
	Dollars   bool                 // its vaults hold dollars, on CastleVaultUSD (nodes/evm_dollars.go)
	Out       *outbox              // transactions signed here that aren't in a block yet (nodes/evm_again.go)
	Sender    string               // the address they're from
	looked    map[string]time.Time // when lost last asked for one
	Signer    signerFunc           // the keys this engine may sign with
	Client    string               // "anvil" or "hardhat"
	ChainID   *big.Int

	FaucetAddr         string
	Contract           string
	PQContract         string       // CastleVaultPQ2, if this node has it (nodes/evm_quantum.go)
	OldContract, oldPQ string       // CastleVault and CastleVaultPQ, if this node has them (nodes/evm_versions.go)
	USDContract        string       // CastleVaultUSD, on Ethereum (nodes/evm_dollars.go)
	Begin              func() error // the one-program console's own part of start (demo/eth.go)

	basics.EventLog
	Txs      map[string]*talk.TxInfo
	txSeq    int
	rejected int
}

func NewEthEngine(cfg EthConfig) *EthEngine {
	e := &EthEngine{Cfg: cfg, Progress: "Starting the " + cfg.Info.Name + " node…", Txs: map[string]*talk.TxInfo{}}
	switch {
	case cfg.RPCURL != "":
		e.Available, e.URL = true, cfg.RPCURL
	default:
		if _, err := os.Stat(cfg.AnvilPath); cfg.AnvilPath != "" && err == nil {
			e.Available = true
		} else if HardhatInstalled(cfg.HardhatDir) {
			e.Available = true
		}
	}
	if !e.Available {
		e.Unavailable = cfg.InstallHint
	}
	return e
}

func (e *EthEngine) Info() talk.ChainInfo { return e.Cfg.Info }
func (e *EthEngine) Fmt(s int64) string   { return basics.FmtCoin(s, e.Cfg.Info.Ticker) }

// ------------------------------------------------------------------ crypto + ABI

func Keccak(parts ...[]byte) []byte {
	h := sha3.NewLegacyKeccak256()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func EthAddress(k *btcec.PrivateKey) string {
	pub := k.PubKey().SerializeUncompressed()
	return "0x" + hex.EncodeToString(Keccak(pub[1:])[12:])
}

func Selector(sig string) []byte { return Keccak([]byte(sig))[:4] }

// Word is b as the contract reads it: 32 bytes. (Whatever is longer is cut:
// numbers and addresses are checked where they come in.)
func Word(b []byte) []byte {
	if len(b) > 32 {
		b = b[len(b)-32:]
	}
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}
func WordInt(n *big.Int) []byte { return Word(n.Bytes()) }
func WordU(n int64) []byte      { return WordInt(big.NewInt(n)) }
func WordAddr(a string) []byte {
	b, _ := hex.DecodeString(strings.TrimPrefix(a, "0x"))
	return Word(b)
}
func ToWei(units int64) *big.Int {
	return new(big.Int).Mul(big.NewInt(units), big.NewInt(basics.WeiPerUnit))
}
func FromWei(w *big.Int) int64 { return new(big.Int).Quo(w, big.NewInt(basics.WeiPerUnit)).Int64() }

func Calldata(sig string, words ...[]byte) string {
	b := append([]byte{}, Selector(sig)...)
	for _, w := range words {
		b = append(b, w...)
	}
	return "0x" + hex.EncodeToString(b)
}

// StateDigest matches CastleVault.stateHash plus the "Ethereum Signed Message" prefix.
func (e *EthEngine) StateDigest(id *big.Int, nonce int64, userUnits int64) []byte {
	return e.Digest(ForState, id, nonce, userUnits)
}

// SettleDigest matches CastleVault.settleHash: both sign it only to settle.
func (e *EthEngine) SettleDigest(id *big.Int, nonce int64, userUnits int64) []byte {
	return e.Digest(ForSettle, id, nonce, userUnits)
}

func (e *EthEngine) Digest(tag string, id *big.Int, nonce int64, userUnits int64) []byte {
	return Keccak([]byte("\x19Ethereum Signed Message:\n32"), e.Message(tag, id, nonce, userUnits))
}

// Message is the contract's stateHash or settleHash (tag says which) for
// this engine's contract.
func (e *EthEngine) Message(tag string, id *big.Int, nonce int64, userUnits int64) []byte {
	nb := make([]byte, 8)
	for i := 0; i < 8; i++ {
		nb[7-i] = byte(nonce >> (8 * i))
	}
	ca, _ := hex.DecodeString(strings.TrimPrefix(e.Contract, "0x"))
	return Keccak([]byte(tag), WordInt(e.ChainID), ca, WordInt(id), nb, WordInt(ToWei(userUnits)))
}

// signState returns r||s||v (65 bytes, v = 27/28).
func SignDigest(k *btcec.PrivateKey, digest []byte) []byte {
	c := secpecdsa.SignCompact(k, digest, false)
	out := make([]byte, 65)
	copy(out, c[1:65])
	out[64] = c[0]
	return out
}

func SigWords(sig []byte) []byte {
	b := append([]byte{}, WordU(int64(sig[64]))...)
	b = append(b, Word(sig[0:32])...)
	return append(b, Word(sig[32:64])...)
}

// ------------------------------------------------------------------ JSON-RPC

type rpcErr struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (e *EthEngine) Call(method string, params ...any) (json.RawMessage, error) {
	if params == nil {
		params = []any{}
	}
	if e.Public {
		return e.Reads().get(method, params, func() (json.RawMessage, error) { return e.rpc(method, params) })
	}
	return e.rpc(method, params)
}

// RPCClient gives up on a node that doesn't answer, so a stuck public node
// can't hold a program's lock forever.
var RPCClient = &http.Client{Timeout: 30 * time.Second}

func (e *EthEngine) rpc(method string, params []any) (json.RawMessage, error) {
	if !e.Public {
		return e.ask(RPCClient, method, params)
	}
	// One public node that hangs mustn't hold up the other coins: it's left
	// alone for a moment (nodes/evm_public.go).
	if e.Reads().resting() {
		return nil, errNodeQuiet
	}
	at := time.Now()
	r, err := e.ask(PublicClient, method, params)
	e.Reads().answered(err, time.Since(at))
	return r, err
}

// nodeErr is a request the node didn't answer, unlike a refusal.
type nodeErr struct{ error }

func NodeGone(err error) error { return nodeErr{err} }

func (e nodeErr) Unwrap() error { return e.error }

func (e *EthEngine) ask(client *http.Client, method string, params []any) (json.RawMessage, error) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	resp, err := client.Post(e.URL, "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, nodeErr{err}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, nodeErr{errors.New("the node is busy (too many requests); it will be tried again shortly")}
	}
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *rpcErr         `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, nodeErr{err}
	}
	if out.Error != nil && e.Sol != nil {
		var d struct{ Err json.RawMessage }
		if json.Unmarshal(out.Error.Data, &d) == nil && len(d.Err) > 0 && string(d.Err) != "null" {
			return nil, solRefusal(d.Err)
		}
	}
	if out.Error != nil {
		msg := out.Error.Message
		if len(out.Error.Data) > 0 {
			msg += " " + string(out.Error.Data)
		}
		return nil, errors.New(msg)
	}
	return out.Result, nil
}

func (e *EthEngine) CallStr(method string, params ...any) (string, error) {
	r, err := e.Call(method, params...)
	if err != nil {
		return "", err
	}
	var s string
	err = json.Unmarshal(r, &s)
	return s, err
}

func HexBig(s string) *big.Int {
	n, _ := new(big.Int).SetString(strings.TrimPrefix(s, "0x"), 16)
	if n == nil {
		return big.NewInt(0)
	}
	return n
}

func (e *EthEngine) Height() int64 {
	if e.Sol != nil {
		slot, _ := e.solNow()
		return int64(slot)
	}
	if e.Public { // the same question chainTime asks, so one request does for both
		r, err := e.Call("eth_getBlockByNumber", "latest", false)
		if err != nil {
			return 0
		}
		var b struct {
			Number string `json:"number"`
		}
		json.Unmarshal(r, &b)
		return HexBig(b.Number).Int64()
	}
	s, err := e.CallStr("eth_blockNumber")
	if err != nil {
		return 0
	}
	return HexBig(s).Int64()
}

func (e *EthEngine) ChainTime() int64 {
	if e.Sol != nil {
		_, now := e.solNow()
		return now
	}
	r, err := e.Call("eth_getBlockByNumber", "latest", false)
	if err != nil {
		return 0
	}
	var b struct {
		Timestamp string `json:"timestamp"`
	}
	json.Unmarshal(r, &b)
	return HexBig(b.Timestamp).Int64()
}

type keyLook struct {
	shown bool
	at    time.Time
}

// KeyShown says whether addr has sent a transaction. An address is a hash
// of its public key, and the first transaction it sends shows the key itself
// on the chain. Once shown it stays shown, so a yes is kept; a no is asked
// again after 15 seconds (keeping requests to public nodes down).
func (e *EthEngine) KeyShown(addr string) bool {
	if e.Sol != nil {
		return true // an address on Solana is a public key
	}
	e.keysMu.Lock()
	k := e.keys[addr]
	e.keysMu.Unlock()
	if k.shown || time.Since(k.at) < 15*time.Second {
		return k.shown
	}
	k = keyLook{at: time.Now()}
	if n, err := e.CallStr("eth_getTransactionCount", addr, "latest"); err == nil {
		k.shown = HexBig(n).Sign() > 0
	}
	e.keysMu.Lock()
	if e.keys == nil {
		e.keys = map[string]keyLook{}
	}
	e.keys[addr] = k
	e.keysMu.Unlock()
	return k.shown
}

func (e *EthEngine) Balance(addr string) *big.Int {
	b, err := e.BalanceOf(addr)
	if err != nil {
		return big.NewInt(0)
	}
	return b
}

// BalanceOf is balance, for callers that must tell an empty address from a
// node that doesn't answer.
func (e *EthEngine) BalanceOf(addr string) (*big.Int, error) {
	if e.Sol != nil {
		return e.solBalance(addr)
	}
	s, err := e.CallStr("eth_getBalance", addr, "latest")
	if err != nil {
		return nil, err
	}
	return HexBig(s), nil
}

func (e *EthEngine) EthCall(data string) ([]byte, error) { return e.EthCallTo(e.Contract, data) }

func (e *EthEngine) EthCallTo(contract, data string) ([]byte, error) {
	s, err := e.CallStr("eth_call", map[string]string{"to": contract, "data": data}, "latest")
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(strings.TrimPrefix(s, "0x"))
}

func RevertReason(err error) string {
	s := err.Error()
	var sol *SolRefused
	if errors.As(err, &sol) && s != "" {
		return strings.ToUpper(s[:1]) + strings.TrimSuffix(s[1:], ".") + "."
	}
	for _, r := range []string{basics.After(s, "reverted with reason string '", "'"), basics.After(s, "execution reverted: ", `"\`)} {
		if r != "" {
			return strings.ToUpper(r[:1]) + r[1:] + "."
		}
	}
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

// Send submits a transaction from an account the node has unlocked or
// impersonates. Reverts are caught when the node estimates gas.
func (e *EthEngine) Send(from string, value *big.Int, data string, info *talk.TxInfo, okTitle, badTitle string) (string, error) {
	tx := map[string]string{"from": from, "to": e.Contract, "data": data}
	if value != nil && value.Sign() > 0 {
		tx["value"] = "0x" + value.Text(16)
	}
	return e.SendRaw(tx, info, okTitle, badTitle)
}

func (e *EthEngine) SendRaw(tx map[string]string, info *talk.TxInfo, okTitle, badTitle string) (string, error) {
	// Simulate against the latest block first so the contract's refusal shows
	// up straight away, the same way a Bitcoin node rejects a bad spend.
	if e.Sol != nil {
		return e.SendAs(tx, nil, info, okTitle, badTitle) // (the node checks it when it's sent)
	}
	gas, err := e.CallStr("eth_estimateGas", tx, "latest")
	if err == nil {
		tx["gas"] = "0x" + new(big.Int).Div(new(big.Int).Mul(HexBig(gas), big.NewInt(13)), big.NewInt(10)).Text(16)
	}
	return e.SendAs(tx, err, info, okTitle, badTitle)
}

// SendAs sends tx as it is (gas already set; maxFeePerGas and
// maxPriorityFeePerGas too if the sender worked them out), or records err,
// the reason it can't be sent, as a refused transaction.
func (e *EthEngine) SendAs(tx map[string]string, err error, info *talk.TxInfo, okTitle, badTitle string) (string, error) {
	info.Seq = e.txSeq
	e.txSeq++
	hash, detail := "", "Sent. Mine a block to confirm it."
	if err == nil {
		if k := e.signerFor(tx["from"]); k != nil {
			hash, err = e.sendSigned(tx, k, info.Before)
			if hash != "" && NodeQuiet(err) {
				err, detail = nil, "The node didn't answer. The same transaction is sent again until it's in a block."
			}
		} else {
			hash, err = e.CallStr("eth_sendTransaction", tx)
		}
	}
	if err != nil {
		e.rejected++
		info.Txid = fmt.Sprintf("not-sent-%d", e.rejected)
		info.Status = "rejected"
		info.Error = RevertReason(err)
		e.Txs[info.Txid] = info
		e.Log("bad", badTitle, "Refused by the contract: "+info.Error, info.Txid)
		return "", err
	}
	info.Txid = hash
	info.Status = "mempool"
	e.Txs[hash] = info
	e.Log("ok", okTitle, detail, hash)
	return hash, nil
}

// Receipt: 0 = pending, 1 = success, -1 = reverted when mined
func (e *EthEngine) Receipt(hash string) int {
	if hash == "" || strings.HasPrefix(hash, "not-sent") {
		return 0
	}
	if t := e.Txs[hash]; t != nil && t.Status == "confirmed" {
		return 1
	}
	if r, ok := e.Reads().final(hash); ok {
		return r
	}
	var rc struct {
		Status      string `json:"status"`
		BlockNumber string `json:"blockNumber"`
	}
	if e.Sol != nil {
		r, slot := e.solReceipt(hash)
		if r == 0 {
			return 0
		}
		rc.Status, rc.BlockNumber = map[int]string{1: "0x1", -1: "0x0"}[r], fmt.Sprintf("0x%x", slot)
	} else {
		r, err := e.Call("eth_getTransactionReceipt", hash)
		if err != nil || string(r) == "null" {
			return 0
		}
		json.Unmarshal(r, &rc)
	}
	t := e.Txs[hash]
	if e.Public {
		e.Reads().forget() // it's in a block now: what was read before that is out of date
	}
	e.Out.Drop(hash)
	delete(e.looked, hash)
	if rc.Status == "0x1" {
		if t != nil {
			t.Status, t.Height = "confirmed", HexBig(rc.BlockNumber).Int64()
		}
		e.Reads().SetFinal(e.Public, hash, 1)
		return 1
	}
	if t != nil && t.Status != "rejected" {
		t.Status, t.Height = "rejected", HexBig(rc.BlockNumber).Int64()
		t.Error = "Reverted when it was mined: another transaction changed the vault first."
		e.Log("bad", t.Label+" failed when mined", t.Error, hash)
	}
	e.Reads().SetFinal(e.Public, hash, -1)
	return -1
}

func (e *EthEngine) Log(kind, title, detail, txid string) {
	e.EventLog.Add(e.Height(), kind, title, detail, txid)
}

// ------------------------------------------------------------------ the test node

func (e *EthEngine) Start() {
	if !e.Available {
		return
	}
	go func() {
		if err := e.start(); err != nil {
			e.Mu.Lock()
			e.InitErr = err.Error()
			e.Mu.Unlock()
		}
	}()
}

func (e *EthEngine) start() error {
	if e.URL == "" {
		port := basics.FreePort()
		e.URL = fmt.Sprintf("http://127.0.0.1:%d", port)
		if _, err := os.Stat(e.Cfg.AnvilPath); e.Cfg.AnvilPath != "" && err == nil {
			args := []string{"--port", fmt.Sprint(port), "--silent"}
			if e.Cfg.ChainID != 0 {
				args = append(args, "--chain-id", fmt.Sprint(e.Cfg.ChainID))
			}
			e.node = exec.Command(e.Cfg.AnvilPath, args...)
			if err := e.node.Start(); err != nil {
				return fmt.Errorf("couldn't start anvil: %v", err)
			}
		} else {
			cmd, err := StartHardhat(e.Cfg.HardhatDir, e.Cfg.ChainID, port)
			if err != nil {
				return err
			}
			e.node = cmd
		}
	}
	for i := 0; ; i++ {
		if _, err := e.CallStr("eth_chainId"); err == nil {
			break
		}
		if i > 120 {
			return fmt.Errorf("the %s node didn't respond", e.Cfg.Info.Name)
		}
		time.Sleep(500 * time.Millisecond)
	}
	e.Mu.Lock()
	defer e.Mu.Unlock()
	e.Progress = "Deploying the CastleVault contract…"

	ver, _ := e.CallStr("web3_clientVersion")
	e.Client = "hardhat"
	if strings.Contains(strings.ToLower(ver), "anvil") {
		e.Client = "anvil"
	}
	cid, err := e.CallStr("eth_chainId")
	if err != nil {
		return err
	}
	e.ChainID = HexBig(cid)
	if _, err := e.Call("evm_setAutomine", false); err != nil {
		return fmt.Errorf("couldn't switch off automining: %v", err)
	}
	var accts []string
	r, err := e.Call("eth_accounts")
	if err != nil {
		return err
	}
	json.Unmarshal(r, &accts)
	if len(accts) == 0 {
		return errors.New("the node has no unlocked dev accounts")
	}
	e.FaucetAddr = accts[0]

	// Deploy the contract, unless a kept one (cfg.Contract) is still on the node.
	if e.Cfg.Contract != "" {
		if e.CodeIs(e.Cfg.Contract, CastleVaultBin) {
			e.Contract = e.Cfg.Contract
		}
	}
	for _, o := range []struct {
		at, bin string
		is      *string
	}{{e.Cfg.OldContract, CastleVaultOldBin, &e.OldContract}, {e.Cfg.OldPQ, CastleVaultPQOldBin, &e.oldPQ}} {
		if o.at != "" && e.CodeIs(o.at, o.bin) {
			*o.is = o.at
		}
	}
	if e.Contract == "" {
		at, err := e.deployLocal(CastleVaultBin, "0x2dc6c0", "the contract")
		if err != nil {
			return err
		}
		e.Contract = at
	}
	if e.Cfg.PQ {
		if err := e.deployPQ(); err != nil {
			return err
		}
		if USDOn(e.Cfg.Info.ID) != "" {
			if err := e.deployUSD(); err != nil {
				return err
			}
		}
	}

	if e.Begin != nil {
		if err := e.Begin(); err != nil {
			return err
		}
	} else {
		e.Call("evm_mine")
	}
	e.Progress = "Ready"
	e.Ready = true
	return nil
}

func (e *EthEngine) Stop() {
	if e.node != nil && e.node.Process != nil {
		e.node.Process.Kill()
		e.node.Wait()
	}
}

// Mine makes n blocks, or one with the clock secs seconds on.
func (e *EthEngine) Mine(n int, secs int64) error {
	if secs > 0 {
		if _, err := e.Call("evm_increaseTime", secs); err != nil {
			return err
		}
		if _, err := e.Call("evm_mine"); err != nil {
			return err
		}
		e.Log("info", "Skipped ahead "+basics.DescribeHours(float64(secs)/60), "One block mined with the clock moved forward.", "")
		return nil
	}
	if n < 1 || n > 500 {
		return basics.UserErr("Mine between 1 and 500 blocks at a time.")
	}
	for i := 0; i < n; i++ {
		if _, err := e.Call("evm_mine"); err != nil {
			return err
		}
	}
	word := "blocks"
	if n == 1 {
		word = "block"
	}
	e.Log("info", fmt.Sprintf("Mined %d %s", n, word), "Each block is about 12 seconds on the real network.", "")
	return nil
}

// Where says how far starting got.
func (e *EthEngine) Where() (progress, failed string, ready bool) {
	e.Mu.Lock()
	defer e.Mu.Unlock()
	return e.Progress, e.InitErr, e.Ready
}

// ------------------------------------------------------------------ for the separate programs

// EthEndpoint is what the separate exchange and wallet programs need to use
// the same node and contract. (In JSON the names "Contract" and "PQContract"
// are still the first versions', so a wallet program from before the second
// ones keeps using the vault it has.)
type EthEndpoint struct {
	URL, Client string
	Contract    string `json:"Contract2,omitempty"`   // CastleVault2
	PQContract  string `json:"PQContract2,omitempty"` // CastleVaultPQ2, the quantum-resistant vault (nodes/evm_quantum.go)
	OldContract string `json:"Contract"`              // the versions before them, for vaults opened there (nodes/evm_versions.go)
	OldPQ       string `json:"PQContract,omitempty"`
	USDContract string `json:",omitempty"` // CastleVaultUSD, the dollar vault (nodes/evm_dollars.go); Ethereum only
	ChainID     string // decimal
	ExitDelay   int64
	SignLocally bool // each program signs its own transactions (public networks; nodes/evm_sign.go)
	Public      bool // a public test network (nodes/evm_public.go): no mining, no faucet
}

func (e *EthEngine) Endpoint() EthEndpoint {
	e.Mu.Lock()
	defer e.Mu.Unlock()
	id := ""
	if e.ChainID != nil {
		id = e.ChainID.String()
	}
	return EthEndpoint{URL: e.URL, Contract: e.Contract, PQContract: e.PQContract, USDContract: e.USDContract, OldContract: e.OldContract, OldPQ: e.oldPQ, Client: e.Client, ChainID: id, ExitDelay: e.Cfg.ExitDelay, SignLocally: e.SignLocal, Public: e.Public}
}

// NewEthLight is a bare EthEngine used only for its RPC, contract and
// signing helpers by the separate programs. It holds no keys of its own.
func NewEthLight(ep EthEndpoint) *EthEngine {
	id, _ := new(big.Int).SetString(ep.ChainID, 10)
	return &EthEngine{URL: ep.URL, Contract: ep.Contract, PQContract: ep.PQContract, OldContract: ep.OldContract, oldPQ: ep.OldPQ, Client: ep.Client, ChainID: id,
		Cfg: EthConfig{ExitDelay: ep.ExitDelay}, Txs: map[string]*talk.TxInfo{}, Ready: true, SignLocal: true, Out: &outbox{}, Public: ep.Public}
}

// FundAddress adds test ETH to an address and lets the node send from it.
// (On the test node, transactions are sent through the node's account
// unlocking; the state and settle signatures are made with each program's
// own key, and those are what the contract checks before moving money.)
func (e *EthEngine) FundAddress(addr string, units int64) error {
	if e.Sol != nil {
		a, err := ParseSolAddr(addr)
		if err != nil {
			return err
		}
		return e.Sol.Sim.Give(a, uint64(units)*basics.LamportsPerUnit)
	}
	e.Mu.Lock()
	defer e.Mu.Unlock()
	bal := new(big.Int).Add(e.Balance(addr), ToWei(units))
	if _, err := e.Call(e.Client+"_setBalance", addr, "0x"+bal.Text(16)); err != nil {
		return err
	}
	_, err := e.Call(e.Client+"_impersonateAccount", addr)
	return err
}

// MineEth mines n blocks, or one block secs seconds later.
func (e *EthEngine) MineEth(n int, secs int64) error {
	if e.Sol != nil {
		return e.Sol.Sim.Mine(n, secs)
	}
	e.Mu.Lock()
	defer e.Mu.Unlock()
	return e.Mine(n, secs)
}

// ------------------------------------------------------------------ the vaults in a contract

// ClaimDigest is what a wallet's EVM key signs to show a vault is its own
// before the exchange registers it under the wallet's account.
func ClaimDigest(chainID *big.Int, contract, vaultID, account string) []byte {
	id := "0"
	if chainID != nil {
		id = chainID.String()
	}
	return Keccak([]byte("castlekeep-claim\n" + id + "\n" + strings.ToLower(contract) + "\n" + vaultID + "\n" + account))
}

// EthChainVault is the contract's record of a vault.
type EthChainVault struct {
	User, Exchange                                 string
	Amount, UserDep, ExchDep, ExitDelay, ExitStart int64
	BestNonce, BestUser                            int64
	HasBest, Closed                                bool
	Gone                                           bool // Solana: over, and its account is gone too
}

// There: the contract has this vault. (Of one that isn't, everything is 0.)
func (cv EthChainVault) There() bool {
	return cv.User != "" && (!strings.HasPrefix(cv.User, "0x") || HexBig(cv.User).Sign() > 0)
}

func VaultRead(id *big.Int) string { return Calldata("vaults(uint256)", WordInt(id)) }

func (e *EthEngine) ReadVaultID(id *big.Int) (EthChainVault, error) {
	if e.Sol != nil {
		return e.SolReadVault(id)
	}
	return e.ReadVaultAt(e.Contract, id)
}

func (e *EthEngine) ReadVaultAt(contract string, id *big.Int) (EthChainVault, error) {
	b, err := e.EthCallTo(contract, VaultRead(id))
	if err != nil || len(b) < 11*32 {
		return EthChainVault{}, errors.New("couldn't read the vault")
	}
	w := func(i int) *big.Int { return new(big.Int).SetBytes(b[i*32 : (i+1)*32]) }
	addr := func(i int) string { return "0x" + hex.EncodeToString(b[i*32+12:(i+1)*32]) }
	return EthChainVault{User: addr(0), Exchange: addr(1), Amount: FromWei(w(2)), UserDep: FromWei(w(3)), ExchDep: FromWei(w(4)),
		ExitDelay: w(5).Int64(), ExitStart: w(6).Int64(), BestNonce: w(7).Int64(), BestUser: FromWei(w(8)),
		HasBest: w(9).Sign() != 0, Closed: w(10).Sign() != 0}, nil
}

// SettleCall is the calldata for settle() with both settle signatures.
func (e *EthEngine) SettleCall(id *big.Int, nonce, userUnits int64, userSig, exchSig []byte) string {
	if e.Sol != nil {
		return e.solSettleData(id, nonce, userUnits, userSig, exchSig)
	}
	return Calldata("settle(uint256,uint64,uint256,(uint8,bytes32,bytes32),(uint8,bytes32,bytes32))",
		WordInt(id), WordU(nonce), WordInt(ToWei(userUnits)), SigWords(userSig), SigWords(exchSig))
}

// SubmitCall is the calldata for submitState() with both state signatures.
func (e *EthEngine) SubmitCall(id *big.Int, nonce, userUnits int64, userSig, exchSig []byte) string {
	return submitData(id, nonce, userUnits, userSig, exchSig)
}

func submitData(id *big.Int, nonce, userUnits int64, userSig, exchSig []byte) string {
	return Calldata("submitState(uint256,uint64,uint256,(uint8,bytes32,bytes32),(uint8,bytes32,bytes32))",
		WordInt(id), WordU(nonce), WordInt(ToWei(userUnits)), SigWords(userSig), SigWords(exchSig))
}

// OpenedID reads the vault number from the Opened event in an open() receipt.
// guess is the number the wallet expected (Solana: its address is right, and
// the slot it was opened in is added).
func (e *EthEngine) OpenedID(txHash string, guess *big.Int) *big.Int {
	if e.Sol != nil {
		at, _ := SolVaultOf(guess)
		if r, slot := e.solReceipt(txHash); r == 1 {
			return SolVaultID(at, uint64(slot))
		}
		if v, _, err := e.solVaultNow(SolVaultID(at, 0)); err == nil && v != nil {
			return SolVaultID(at, v.Opened)
		}
		return nil
	}
	r, err := e.Call("eth_getTransactionReceipt", txHash)
	if err != nil {
		return nil
	}
	var rc struct {
		Logs []struct {
			Address string   `json:"address"`
			Topics  []string `json:"topics"`
		} `json:"logs"`
	}
	if json.Unmarshal(r, &rc) != nil {
		return nil
	}
	topic := "0x" + hex.EncodeToString(Keccak([]byte("Opened(uint256,address,address,uint256,uint64)")))
	for _, l := range rc.Logs {
		if strings.EqualFold(l.Address, e.Contract) && len(l.Topics) > 1 && strings.EqualFold(l.Topics[0], topic) {
			return HexBig(l.Topics[1])
		}
	}
	return nil
}
