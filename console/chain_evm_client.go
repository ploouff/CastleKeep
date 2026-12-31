package main

// EthEngine is a program's side of one EVM chain or Solana (chain_sol_engine.go):
// it asks the node, sends transactions, and knows how the vault contracts are
// called and what their signatures are over. Whether a signature is good is
// decided in rules_evm.go. The chains program also starts the test node with it.

import (
	"bytes"
	"castlekeep-console/contract"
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

	http "castlekeep-console/nethttp"

	"github.com/btcsuite/btcd/btcec/v2"
	secpecdsa "github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"
)

var castleVaultBin = contract.Vault

const weiPerUnit = 10_000_000_000 // 1e10 wei = 0.00000001 ETH

// What a signature is for: a state, or settling at once. The contract tells
// them apart, so a trade's signature can never close a vault early.
const (
	forState  = "castlekeep-state"
	forSettle = "castlekeep-settle"
)

type EthConfig struct {
	Info         ChainInfo
	AnvilPath    string // start this Anvil if it exists
	HardhatDir   string // or start a Hardhat node from this folder (it has node_modules\hardhat)
	ChainID      int64  // chain ID for a node started here (0: the node's default)
	RPCURL       string // or connect to an already-running node
	InstallHint  string
	ExitDelay    int64 // seconds
	DefaultPrice int64
	Contract     string // reuse this deployed contract if it is still on the node
	PQ           bool   // also put CastleVaultPQ on the node (the separate programs; chain_evm_quantum.go)
	PQContract   string // reuse this deployed CastleVaultPQ2 if it is still on the node
	OldContract  string // and the versions before them, for the vaults there (chain_evm_versions.go)
	OldPQ        string
	USDContract  string // Ethereum: and this CastleVaultUSD (it comes with PQ too)
}

type EthEngine struct {
	cfg EthConfig
	mu  sync.Mutex

	keysMu sync.Mutex
	keys   map[string]keyLook // keyShown's answers by address

	available   bool
	unavailable string
	ready       bool
	progress    string
	initErr     string

	node      *exec.Cmd
	url       string
	signLocal bool // sign transactions here and send them raw (chain_evm_sign.go)
	public    bool // a public test network: reads are cached briefly (chain_evm_public.go)
	cache     rpcCache
	shared    *rpcCache            // another engine's cache on the same node, used instead (reads)
	sol       *solBack             // it's on Solana (chain_sol_engine.go)
	older     *EthEngine           // the contract before this one, where older vaults are (chain_evm_versions.go)
	bin       string               // the code of this engine's contract, if it isn't the usual (vaultBin)
	dollars   bool                 // its vaults hold dollars, on CastleVaultUSD (chain_evm_dollars.go)
	out       *outbox              // transactions signed here that aren't in a block yet (chain_evm_again.go)
	sender    string               // the address they're from
	looked    map[string]time.Time // when lost last asked for one
	signer    signerFunc           // the keys this engine may sign with
	client    string               // "anvil" or "hardhat"
	chainID   *big.Int

	faucetAddr         string
	contract           string
	pqContract         string       // CastleVaultPQ2, if this node has it (chain_evm_quantum.go)
	oldContract, oldPQ string       // CastleVault and CastleVaultPQ, if this node has them (chain_evm_versions.go)
	usdContract        string       // CastleVaultUSD, on Ethereum (chain_evm_dollars.go)
	begin              func() error // the one-program console's own part of start (console_eth.go)

	eventLog
	txs      map[string]*TxInfo
	txSeq    int
	rejected int
}

func NewEthEngine(cfg EthConfig) *EthEngine {
	e := &EthEngine{cfg: cfg, progress: "Starting the " + cfg.Info.Name + " node…", txs: map[string]*TxInfo{}}
	switch {
	case cfg.RPCURL != "":
		e.available, e.url = true, cfg.RPCURL
	default:
		if _, err := os.Stat(cfg.AnvilPath); cfg.AnvilPath != "" && err == nil {
			e.available = true
		} else if hardhatInstalled(cfg.HardhatDir) {
			e.available = true
		}
	}
	if !e.available {
		e.unavailable = cfg.InstallHint
	}
	return e
}

func (e *EthEngine) Info() ChainInfo    { return e.cfg.Info }
func (e *EthEngine) fmt(s int64) string { return fmtCoin(s, e.cfg.Info.Ticker) }

// ------------------------------------------------------------------ crypto + ABI

func keccak(parts ...[]byte) []byte {
	h := sha3.NewLegacyKeccak256()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func ethAddress(k *btcec.PrivateKey) string {
	pub := k.PubKey().SerializeUncompressed()
	return "0x" + hex.EncodeToString(keccak(pub[1:])[12:])
}

func selector(sig string) []byte { return keccak([]byte(sig))[:4] }

// word is b as the contract reads it: 32 bytes. (Whatever is longer is cut:
// numbers and addresses are checked where they come in.)
func word(b []byte) []byte {
	if len(b) > 32 {
		b = b[len(b)-32:]
	}
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}
func wordInt(n *big.Int) []byte { return word(n.Bytes()) }
func wordU(n int64) []byte      { return wordInt(big.NewInt(n)) }
func wordAddr(a string) []byte {
	b, _ := hex.DecodeString(strings.TrimPrefix(a, "0x"))
	return word(b)
}
func toWei(units int64) *big.Int { return new(big.Int).Mul(big.NewInt(units), big.NewInt(weiPerUnit)) }
func fromWei(w *big.Int) int64   { return new(big.Int).Quo(w, big.NewInt(weiPerUnit)).Int64() }

func calldata(sig string, words ...[]byte) string {
	b := append([]byte{}, selector(sig)...)
	for _, w := range words {
		b = append(b, w...)
	}
	return "0x" + hex.EncodeToString(b)
}

// stateDigest matches CastleVault.stateHash plus the "Ethereum Signed Message" prefix.
func (e *EthEngine) stateDigest(id *big.Int, nonce int64, userUnits int64) []byte {
	return e.digest(forState, id, nonce, userUnits)
}

// settleDigest matches CastleVault.settleHash: both sign it only to settle.
func (e *EthEngine) settleDigest(id *big.Int, nonce int64, userUnits int64) []byte {
	return e.digest(forSettle, id, nonce, userUnits)
}

func (e *EthEngine) digest(tag string, id *big.Int, nonce int64, userUnits int64) []byte {
	return keccak([]byte("\x19Ethereum Signed Message:\n32"), e.message(tag, id, nonce, userUnits))
}

// message is the contract's stateHash or settleHash (tag says which) for
// this engine's contract.
func (e *EthEngine) message(tag string, id *big.Int, nonce int64, userUnits int64) []byte {
	nb := make([]byte, 8)
	for i := 0; i < 8; i++ {
		nb[7-i] = byte(nonce >> (8 * i))
	}
	ca, _ := hex.DecodeString(strings.TrimPrefix(e.contract, "0x"))
	return keccak([]byte(tag), wordInt(e.chainID), ca, wordInt(id), nb, wordInt(toWei(userUnits)))
}

// signState returns r||s||v (65 bytes, v = 27/28).
func signDigest(k *btcec.PrivateKey, digest []byte) []byte {
	c := secpecdsa.SignCompact(k, digest, false)
	out := make([]byte, 65)
	copy(out, c[1:65])
	out[64] = c[0]
	return out
}

func sigWords(sig []byte) []byte {
	b := append([]byte{}, wordU(int64(sig[64]))...)
	b = append(b, word(sig[0:32])...)
	return append(b, word(sig[32:64])...)
}

// ------------------------------------------------------------------ JSON-RPC

type rpcErr struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (e *EthEngine) call(method string, params ...any) (json.RawMessage, error) {
	if params == nil {
		params = []any{}
	}
	if e.public {
		return e.reads().get(method, params, func() (json.RawMessage, error) { return e.rpc(method, params) })
	}
	return e.rpc(method, params)
}

// rpcClient gives up on a node that doesn't answer, so a stuck public node
// can't hold a program's lock forever.
var rpcClient = &http.Client{Timeout: 30 * time.Second}

func (e *EthEngine) rpc(method string, params []any) (json.RawMessage, error) {
	if !e.public {
		return e.ask(rpcClient, method, params)
	}
	// One public node that hangs mustn't hold up the other coins: it's left
	// alone for a moment (chain_evm_public.go).
	if e.reads().resting() {
		return nil, errNodeQuiet
	}
	at := time.Now()
	r, err := e.ask(publicClient, method, params)
	e.reads().answered(err, time.Since(at))
	return r, err
}

// nodeErr is a request the node didn't answer, unlike a refusal.
type nodeErr struct{ error }

func nodeGone(err error) error { return nodeErr{err} }

func (e nodeErr) Unwrap() error { return e.error }

func (e *EthEngine) ask(client *http.Client, method string, params []any) (json.RawMessage, error) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	resp, err := client.Post(e.url, "application/json", bytes.NewReader(body))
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
	if out.Error != nil && e.sol != nil {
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

func (e *EthEngine) callStr(method string, params ...any) (string, error) {
	r, err := e.call(method, params...)
	if err != nil {
		return "", err
	}
	var s string
	err = json.Unmarshal(r, &s)
	return s, err
}

func hexBig(s string) *big.Int {
	n, _ := new(big.Int).SetString(strings.TrimPrefix(s, "0x"), 16)
	if n == nil {
		return big.NewInt(0)
	}
	return n
}

func (e *EthEngine) height() int64 {
	if e.sol != nil {
		slot, _ := e.solNow()
		return int64(slot)
	}
	if e.public { // the same question chainTime asks, so one request does for both
		r, err := e.call("eth_getBlockByNumber", "latest", false)
		if err != nil {
			return 0
		}
		var b struct {
			Number string `json:"number"`
		}
		json.Unmarshal(r, &b)
		return hexBig(b.Number).Int64()
	}
	s, err := e.callStr("eth_blockNumber")
	if err != nil {
		return 0
	}
	return hexBig(s).Int64()
}

func (e *EthEngine) chainTime() int64 {
	if e.sol != nil {
		_, now := e.solNow()
		return now
	}
	r, err := e.call("eth_getBlockByNumber", "latest", false)
	if err != nil {
		return 0
	}
	var b struct {
		Timestamp string `json:"timestamp"`
	}
	json.Unmarshal(r, &b)
	return hexBig(b.Timestamp).Int64()
}

type keyLook struct {
	shown bool
	at    time.Time
}

// keyShown says whether addr has sent a transaction. An address is a hash
// of its public key, and the first transaction it sends shows the key itself
// on the chain. Once shown it stays shown, so a yes is kept; a no is asked
// again after 15 seconds (keeping requests to public nodes down).
func (e *EthEngine) keyShown(addr string) bool {
	if e.sol != nil {
		return true // an address on Solana is a public key
	}
	e.keysMu.Lock()
	k := e.keys[addr]
	e.keysMu.Unlock()
	if k.shown || time.Since(k.at) < 15*time.Second {
		return k.shown
	}
	k = keyLook{at: time.Now()}
	if n, err := e.callStr("eth_getTransactionCount", addr, "latest"); err == nil {
		k.shown = hexBig(n).Sign() > 0
	}
	e.keysMu.Lock()
	if e.keys == nil {
		e.keys = map[string]keyLook{}
	}
	e.keys[addr] = k
	e.keysMu.Unlock()
	return k.shown
}

func (e *EthEngine) balance(addr string) *big.Int {
	b, err := e.balanceOf(addr)
	if err != nil {
		return big.NewInt(0)
	}
	return b
}

// balanceOf is balance, for callers that must tell an empty address from a
// node that doesn't answer.
func (e *EthEngine) balanceOf(addr string) (*big.Int, error) {
	if e.sol != nil {
		return e.solBalance(addr)
	}
	s, err := e.callStr("eth_getBalance", addr, "latest")
	if err != nil {
		return nil, err
	}
	return hexBig(s), nil
}

func (e *EthEngine) ethCall(data string) ([]byte, error) { return e.ethCallTo(e.contract, data) }

func (e *EthEngine) ethCallTo(contract, data string) ([]byte, error) {
	s, err := e.callStr("eth_call", map[string]string{"to": contract, "data": data}, "latest")
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(strings.TrimPrefix(s, "0x"))
}

func revertReason(err error) string {
	s := err.Error()
	var sol *solRefused
	if errors.As(err, &sol) && s != "" {
		return strings.ToUpper(s[:1]) + strings.TrimSuffix(s[1:], ".") + "."
	}
	for _, r := range []string{after(s, "reverted with reason string '", "'"), after(s, "execution reverted: ", `"\`)} {
		if r != "" {
			return strings.ToUpper(r[:1]) + r[1:] + "."
		}
	}
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

// send submits a transaction from an account the node has unlocked or
// impersonates. Reverts are caught when the node estimates gas.
func (e *EthEngine) send(from string, value *big.Int, data string, info *TxInfo, okTitle, badTitle string) (string, error) {
	tx := map[string]string{"from": from, "to": e.contract, "data": data}
	if value != nil && value.Sign() > 0 {
		tx["value"] = "0x" + value.Text(16)
	}
	return e.sendRaw(tx, info, okTitle, badTitle)
}

func (e *EthEngine) sendRaw(tx map[string]string, info *TxInfo, okTitle, badTitle string) (string, error) {
	// Simulate against the latest block first so the contract's refusal shows
	// up straight away, the same way a Bitcoin node rejects a bad spend.
	if e.sol != nil {
		return e.sendAs(tx, nil, info, okTitle, badTitle) // (the node checks it when it's sent)
	}
	gas, err := e.callStr("eth_estimateGas", tx, "latest")
	if err == nil {
		tx["gas"] = "0x" + new(big.Int).Div(new(big.Int).Mul(hexBig(gas), big.NewInt(13)), big.NewInt(10)).Text(16)
	}
	return e.sendAs(tx, err, info, okTitle, badTitle)
}

// sendAs sends tx as it is (gas already set; maxFeePerGas and
// maxPriorityFeePerGas too if the sender worked them out), or records err,
// the reason it can't be sent, as a refused transaction.
func (e *EthEngine) sendAs(tx map[string]string, err error, info *TxInfo, okTitle, badTitle string) (string, error) {
	info.Seq = e.txSeq
	e.txSeq++
	hash, detail := "", "Sent. Mine a block to confirm it."
	if err == nil {
		if k := e.signerFor(tx["from"]); k != nil {
			hash, err = e.sendSigned(tx, k, info.before)
			if hash != "" && nodeQuiet(err) {
				err, detail = nil, "The node didn't answer. The same transaction is sent again until it's in a block."
			}
		} else {
			hash, err = e.callStr("eth_sendTransaction", tx)
		}
	}
	if err != nil {
		e.rejected++
		info.Txid = fmt.Sprintf("not-sent-%d", e.rejected)
		info.Status = "rejected"
		info.Error = revertReason(err)
		e.txs[info.Txid] = info
		e.log("bad", badTitle, "Refused by the contract: "+info.Error, info.Txid)
		return "", err
	}
	info.Txid = hash
	info.Status = "mempool"
	e.txs[hash] = info
	e.log("ok", okTitle, detail, hash)
	return hash, nil
}

// receipt: 0 = pending, 1 = success, -1 = reverted when mined
func (e *EthEngine) receipt(hash string) int {
	if hash == "" || strings.HasPrefix(hash, "not-sent") {
		return 0
	}
	if t := e.txs[hash]; t != nil && t.Status == "confirmed" {
		return 1
	}
	if r, ok := e.reads().final(hash); ok {
		return r
	}
	var rc struct {
		Status      string `json:"status"`
		BlockNumber string `json:"blockNumber"`
	}
	if e.sol != nil {
		r, slot := e.solReceipt(hash)
		if r == 0 {
			return 0
		}
		rc.Status, rc.BlockNumber = map[int]string{1: "0x1", -1: "0x0"}[r], fmt.Sprintf("0x%x", slot)
	} else {
		r, err := e.call("eth_getTransactionReceipt", hash)
		if err != nil || string(r) == "null" {
			return 0
		}
		json.Unmarshal(r, &rc)
	}
	t := e.txs[hash]
	if e.public {
		e.reads().forget() // it's in a block now: what was read before that is out of date
	}
	e.out.drop(hash)
	delete(e.looked, hash)
	if rc.Status == "0x1" {
		if t != nil {
			t.Status, t.Height = "confirmed", hexBig(rc.BlockNumber).Int64()
		}
		e.reads().setFinal(e.public, hash, 1)
		return 1
	}
	if t != nil && t.Status != "rejected" {
		t.Status, t.Height = "rejected", hexBig(rc.BlockNumber).Int64()
		t.Error = "Reverted when it was mined: another transaction changed the vault first."
		e.log("bad", t.Label+" failed when mined", t.Error, hash)
	}
	e.reads().setFinal(e.public, hash, -1)
	return -1
}

func (e *EthEngine) log(kind, title, detail, txid string) {
	e.eventLog.add(e.height(), kind, title, detail, txid)
}

// ------------------------------------------------------------------ the test node

func (e *EthEngine) Start() {
	if !e.available {
		return
	}
	go func() {
		if err := e.start(); err != nil {
			e.mu.Lock()
			e.initErr = err.Error()
			e.mu.Unlock()
		}
	}()
}

func (e *EthEngine) start() error {
	if e.url == "" {
		port := freePort()
		e.url = fmt.Sprintf("http://127.0.0.1:%d", port)
		if _, err := os.Stat(e.cfg.AnvilPath); e.cfg.AnvilPath != "" && err == nil {
			args := []string{"--port", fmt.Sprint(port), "--silent"}
			if e.cfg.ChainID != 0 {
				args = append(args, "--chain-id", fmt.Sprint(e.cfg.ChainID))
			}
			e.node = exec.Command(e.cfg.AnvilPath, args...)
			if err := e.node.Start(); err != nil {
				return fmt.Errorf("couldn't start anvil: %v", err)
			}
		} else {
			cmd, err := startHardhat(e.cfg.HardhatDir, e.cfg.ChainID, port)
			if err != nil {
				return err
			}
			e.node = cmd
		}
	}
	for i := 0; ; i++ {
		if _, err := e.callStr("eth_chainId"); err == nil {
			break
		}
		if i > 120 {
			return fmt.Errorf("the %s node didn't respond", e.cfg.Info.Name)
		}
		time.Sleep(500 * time.Millisecond)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.progress = "Deploying the CastleVault contract…"

	ver, _ := e.callStr("web3_clientVersion")
	e.client = "hardhat"
	if strings.Contains(strings.ToLower(ver), "anvil") {
		e.client = "anvil"
	}
	cid, err := e.callStr("eth_chainId")
	if err != nil {
		return err
	}
	e.chainID = hexBig(cid)
	if _, err := e.call("evm_setAutomine", false); err != nil {
		return fmt.Errorf("couldn't switch off automining: %v", err)
	}
	var accts []string
	r, err := e.call("eth_accounts")
	if err != nil {
		return err
	}
	json.Unmarshal(r, &accts)
	if len(accts) == 0 {
		return errors.New("the node has no unlocked dev accounts")
	}
	e.faucetAddr = accts[0]

	// Deploy the contract, unless a kept one (cfg.Contract) is still on the node.
	if e.cfg.Contract != "" {
		if e.codeIs(e.cfg.Contract, castleVaultBin) {
			e.contract = e.cfg.Contract
		}
	}
	for _, o := range []struct {
		at, bin string
		is      *string
	}{{e.cfg.OldContract, castleVaultOldBin, &e.oldContract}, {e.cfg.OldPQ, castleVaultPQOldBin, &e.oldPQ}} {
		if o.at != "" && e.codeIs(o.at, o.bin) {
			*o.is = o.at
		}
	}
	if e.contract == "" {
		at, err := e.deployLocal(castleVaultBin, "0x2dc6c0", "the contract")
		if err != nil {
			return err
		}
		e.contract = at
	}
	if e.cfg.PQ {
		if err := e.deployPQ(); err != nil {
			return err
		}
		if usdOn(e.cfg.Info.ID) != "" {
			if err := e.deployUSD(); err != nil {
				return err
			}
		}
	}

	if e.begin != nil {
		if err := e.begin(); err != nil {
			return err
		}
	} else {
		e.call("evm_mine")
	}
	e.progress = "Ready"
	e.ready = true
	return nil
}

func (e *EthEngine) Stop() {
	if e.node != nil && e.node.Process != nil {
		e.node.Process.Kill()
		e.node.Wait()
	}
}

// mine makes n blocks, or one with the clock secs seconds on.
func (e *EthEngine) mine(n int, secs int64) error {
	if secs > 0 {
		if _, err := e.call("evm_increaseTime", secs); err != nil {
			return err
		}
		if _, err := e.call("evm_mine"); err != nil {
			return err
		}
		e.log("info", "Skipped ahead "+describeHours(float64(secs)/60), "One block mined with the clock moved forward.", "")
		return nil
	}
	if n < 1 || n > 500 {
		return userErr("Mine between 1 and 500 blocks at a time.")
	}
	for i := 0; i < n; i++ {
		if _, err := e.call("evm_mine"); err != nil {
			return err
		}
	}
	word := "blocks"
	if n == 1 {
		word = "block"
	}
	e.log("info", fmt.Sprintf("Mined %d %s", n, word), "Each block is about 12 seconds on the real network.", "")
	return nil
}

// where says how far starting got.
func (e *EthEngine) where() (progress, failed string, ready bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.progress, e.initErr, e.ready
}

// ------------------------------------------------------------------ for the separate programs

// EthEndpoint is what the separate exchange and wallet programs need to use
// the same node and contract. (In JSON the names "Contract" and "PQContract"
// are still the first versions', so a wallet program from before the second
// ones keeps using the vault it has.)
type EthEndpoint struct {
	URL, Client string
	Contract    string `json:"Contract2,omitempty"`   // CastleVault2
	PQContract  string `json:"PQContract2,omitempty"` // CastleVaultPQ2, the quantum-resistant vault (chain_evm_quantum.go)
	OldContract string `json:"Contract"`              // the versions before them, for vaults opened there (chain_evm_versions.go)
	OldPQ       string `json:"PQContract,omitempty"`
	USDContract string `json:",omitempty"` // CastleVaultUSD, the dollar vault (chain_evm_dollars.go); Ethereum only
	ChainID     string // decimal
	ExitDelay   int64
	SignLocally bool // each program signs its own transactions (public networks; chain_evm_sign.go)
	Public      bool // a public test network (chain_evm_public.go): no mining, no faucet
}

func (e *EthEngine) Endpoint() EthEndpoint {
	e.mu.Lock()
	defer e.mu.Unlock()
	id := ""
	if e.chainID != nil {
		id = e.chainID.String()
	}
	return EthEndpoint{URL: e.url, Contract: e.contract, PQContract: e.pqContract, USDContract: e.usdContract, OldContract: e.oldContract, OldPQ: e.oldPQ, Client: e.client, ChainID: id, ExitDelay: e.cfg.ExitDelay, SignLocally: e.signLocal, Public: e.public}
}

// newEthLight is a bare EthEngine used only for its RPC, contract and
// signing helpers by the separate programs. It holds no keys of its own.
func newEthLight(ep EthEndpoint) *EthEngine {
	id, _ := new(big.Int).SetString(ep.ChainID, 10)
	return &EthEngine{url: ep.URL, contract: ep.Contract, pqContract: ep.PQContract, oldContract: ep.OldContract, oldPQ: ep.OldPQ, client: ep.Client, chainID: id,
		cfg: EthConfig{ExitDelay: ep.ExitDelay}, txs: map[string]*TxInfo{}, ready: true, signLocal: true, out: &outbox{}, public: ep.Public}
}

// FundAddress adds test ETH to an address and lets the node send from it.
// (On the test node, transactions are sent through the node's account
// unlocking; the state and settle signatures are made with each program's
// own key, and those are what the contract checks before moving money.)
func (e *EthEngine) FundAddress(addr string, units int64) error {
	if e.sol != nil {
		a, err := parseSolAddr(addr)
		if err != nil {
			return err
		}
		return e.sol.sim.give(a, uint64(units)*lamportsPerUnit)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	bal := new(big.Int).Add(e.balance(addr), toWei(units))
	if _, err := e.call(e.client+"_setBalance", addr, "0x"+bal.Text(16)); err != nil {
		return err
	}
	_, err := e.call(e.client+"_impersonateAccount", addr)
	return err
}

// MineEth mines n blocks, or one block secs seconds later.
func (e *EthEngine) MineEth(n int, secs int64) error {
	if e.sol != nil {
		return e.sol.sim.mine(n, secs)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.mine(n, secs)
}

// ------------------------------------------------------------------ the vaults in a contract

// claimDigest is what a wallet's EVM key signs to show a vault is its own
// before the exchange registers it under the wallet's account.
func claimDigest(chainID *big.Int, contract, vaultID, account string) []byte {
	id := "0"
	if chainID != nil {
		id = chainID.String()
	}
	return keccak([]byte("castlekeep-claim\n" + id + "\n" + strings.ToLower(contract) + "\n" + vaultID + "\n" + account))
}

// ethChainVault is the contract's record of a vault.
type ethChainVault struct {
	user, exchange                                 string
	amount, userDep, exchDep, exitDelay, exitStart int64
	bestNonce, bestUser                            int64
	hasBest, closed                                bool
	gone                                           bool // Solana: over, and its account is gone too
}

// there: the contract has this vault. (Of one that isn't, everything is 0.)
func (cv ethChainVault) there() bool {
	return cv.user != "" && (!strings.HasPrefix(cv.user, "0x") || hexBig(cv.user).Sign() > 0)
}

func vaultRead(id *big.Int) string { return calldata("vaults(uint256)", wordInt(id)) }

func (e *EthEngine) readVaultID(id *big.Int) (ethChainVault, error) {
	if e.sol != nil {
		return e.solReadVault(id)
	}
	return e.readVaultAt(e.contract, id)
}

func (e *EthEngine) readVaultAt(contract string, id *big.Int) (ethChainVault, error) {
	b, err := e.ethCallTo(contract, vaultRead(id))
	if err != nil || len(b) < 11*32 {
		return ethChainVault{}, errors.New("couldn't read the vault")
	}
	w := func(i int) *big.Int { return new(big.Int).SetBytes(b[i*32 : (i+1)*32]) }
	addr := func(i int) string { return "0x" + hex.EncodeToString(b[i*32+12:(i+1)*32]) }
	return ethChainVault{user: addr(0), exchange: addr(1), amount: fromWei(w(2)), userDep: fromWei(w(3)), exchDep: fromWei(w(4)),
		exitDelay: w(5).Int64(), exitStart: w(6).Int64(), bestNonce: w(7).Int64(), bestUser: fromWei(w(8)),
		hasBest: w(9).Sign() != 0, closed: w(10).Sign() != 0}, nil
}

// settleCall is the calldata for settle() with both settle signatures.
func (e *EthEngine) settleCall(id *big.Int, nonce, userUnits int64, userSig, exchSig []byte) string {
	if e.sol != nil {
		return e.solSettleData(id, nonce, userUnits, userSig, exchSig)
	}
	return calldata("settle(uint256,uint64,uint256,(uint8,bytes32,bytes32),(uint8,bytes32,bytes32))",
		wordInt(id), wordU(nonce), wordInt(toWei(userUnits)), sigWords(userSig), sigWords(exchSig))
}

// submitCall is the calldata for submitState() with both state signatures.
func (e *EthEngine) submitCall(id *big.Int, nonce, userUnits int64, userSig, exchSig []byte) string {
	return submitData(id, nonce, userUnits, userSig, exchSig)
}

func submitData(id *big.Int, nonce, userUnits int64, userSig, exchSig []byte) string {
	return calldata("submitState(uint256,uint64,uint256,(uint8,bytes32,bytes32),(uint8,bytes32,bytes32))",
		wordInt(id), wordU(nonce), wordInt(toWei(userUnits)), sigWords(userSig), sigWords(exchSig))
}

// openedID reads the vault number from the Opened event in an open() receipt.
// guess is the number the wallet expected (Solana: its address is right, and
// the slot it was opened in is added).
func (e *EthEngine) openedID(txHash string, guess *big.Int) *big.Int {
	if e.sol != nil {
		at, _ := solVaultOf(guess)
		if r, slot := e.solReceipt(txHash); r == 1 {
			return solVaultID(at, uint64(slot))
		}
		if v, _, err := e.solVaultNow(solVaultID(at, 0)); err == nil && v != nil {
			return solVaultID(at, v.Opened)
		}
		return nil
	}
	r, err := e.call("eth_getTransactionReceipt", txHash)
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
	topic := "0x" + hex.EncodeToString(keccak([]byte("Opened(uint256,address,address,uint256,uint64)")))
	for _, l := range rc.Logs {
		if strings.EqualFold(l.Address, e.contract) && len(l.Topics) > 1 && strings.EqualFold(l.Topics[0], topic) {
			return hexBig(l.Topics[1])
		}
	}
	return nil
}
