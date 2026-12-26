package main

// EthEngine runs Castlekeep on a local Ethereum test chain (Anvil or a
// Hardhat node) using the CastleVault smart contract in contract/.

import (
	"bytes"
	http "castlekeep-console/nethttp"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	secpecdsa "github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"
)

//go:embed contract/CastleVault2.bin
var castleVaultBin string

const weiPerUnit = 10_000_000_000 // 1e10 wei = 0.00000001 ETH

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

type ethState struct {
	Index    int
	Label    string
	UserSats int64
	ExchSats int64
	Height   int64
	userSig  []byte // 65 bytes r||s||v
	exchSig  []byte
}

type ethVault struct {
	id          *big.Int
	amount      int64 // units, total locked
	userDeposit int64
	exchDeposit int64
	fundTx      string
	fundAmt     int64
	fundDone    bool
	states      []*ethState
	openTx      string
	exitTx      string
	closeTx     string
	closeKind   string
	exchPend    string // latest state submission by the exchange
	userPend    string // latest state submission by your watchtower
	exchLast    int    // state index the exchange last submitted
	userLast    int
}

func (v *ethVault) latest() *ethState { return v.states[len(v.states)-1] }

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

	userKey, exchKey   *btcec.PrivateKey
	userAddr, exchAddr string
	faucetAddr         string
	contract           string
	pqContract         string // CastleVaultPQ2, if this node has it (chain_evm_quantum.go)
	oldContract, oldPQ string // CastleVault and CastleVaultPQ, if this node has them (chain_evm_versions.go)
	usdContract        string // CastleVaultUSD, on Ethereum (chain_evm_dollars.go)
	exchStart          *big.Int
	exchReceived       int64

	tradeBook
	userWT bool
	vault  *ethVault
	eventLog
	txs      map[string]*TxInfo
	txSeq    int
	rejected int
}

func NewEthEngine(cfg EthConfig) *EthEngine {
	uk, _ := btcec.NewPrivateKey()
	ek, _ := btcec.NewPrivateKey()
	e := &EthEngine{
		cfg: cfg, progress: "Starting the " + cfg.Info.Name + " node…",
		userKey: uk, exchKey: ek, userAddr: ethAddress(uk), exchAddr: ethAddress(ek),
		tradeBook: tradeBook{acct: NewAccount(), price: cfg.DefaultPrice, mode: "honest"},
		userWT:    true,
		txs:       map[string]*TxInfo{},
	}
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
	return e.digest("castlekeep-state", id, nonce, userUnits)
}

// settleDigest matches CastleVault.settleHash: both sign it only to settle.
func (e *EthEngine) settleDigest(id *big.Int, nonce int64, userUnits int64) []byte {
	return e.digest("castlekeep-settle", id, nonce, userUnits)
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

// ------------------------------------------------------------------ lifecycle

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
		hash, err := e.callStr("eth_sendTransaction", map[string]string{
			"from": e.faucetAddr, "data": "0x" + strings.TrimSpace(castleVaultBin), "gas": "0x2dc6c0"})
		if err != nil {
			return fmt.Errorf("couldn't deploy the contract: %v", err)
		}
		if _, err := e.call("evm_mine"); err != nil {
			return err
		}
		rr, err := e.call("eth_getTransactionReceipt", hash)
		if err != nil {
			return err
		}
		var rc struct {
			ContractAddress string `json:"contractAddress"`
			Status          string `json:"status"`
		}
		json.Unmarshal(rr, &rc)
		if rc.Status != "0x1" || rc.ContractAddress == "" {
			return errors.New("contract deployment failed")
		}
		e.contract = rc.ContractAddress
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

	// Fund and unlock the two parties.
	for _, a := range []struct {
		addr string
		wei  *big.Int
	}{{e.userAddr, toWei(2 * unit)}, {e.exchAddr, toWei(10 * unit)}} {
		if _, err := e.call(e.client+"_setBalance", a.addr, "0x"+a.wei.Text(16)); err != nil {
			return fmt.Errorf("couldn't fund test account: %v", err)
		}
		if _, err := e.call(e.client+"_impersonateAccount", a.addr); err != nil {
			return fmt.Errorf("couldn't unlock test account: %v", err)
		}
	}
	e.call("evm_mine")
	e.exchStart = e.balance(e.exchAddr)
	e.log("info", "Test chain ready", fmt.Sprintf("CastleVault contract at %s on a local %s node.", e.contract, map[string]string{"anvil": "Anvil", "hardhat": "Hardhat"}[e.client]), "")
	e.log("info", "Your wallet has 2 test "+e.cfg.Info.Ticker, "Lock some into a vault to start trading. Gas fees come out of your wallet, as on the real network.", "")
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

// ------------------------------------------------------------------ on-chain vault

func (e *EthEngine) readVault() (ethChainVault, error) { return e.readVaultID(e.vault.id) }

func (e *EthEngine) vaultStatus() string {
	v := e.vault
	if v == nil {
		return "none"
	}
	if v.closeTx != "" {
		switch e.receipt(v.closeTx) {
		case 1:
			return "closed"
		case -1:
			v.closeTx, v.closeKind = "", ""
		default:
			return "closing"
		}
	}
	if v.exitTx != "" && e.receipt(v.exitTx) == -1 {
		v.exitTx = ""
	}
	if e.receipt(v.openTx) != 1 {
		return "funding"
	}
	if v.exitTx != "" {
		if e.receipt(v.exitTx) != 1 {
			return "exit_pending"
		}
		cv, _ := e.readVault()
		if e.chainTime() >= cv.exitStart+e.cfg.ExitDelay {
			return "ready"
		}
		return "exit_window"
	}
	return "open"
}

func (e *EthEngine) newState(label string, user, exch int64) *ethState {
	v := e.vault
	s := &ethState{Index: len(v.states), Label: label, UserSats: user, ExchSats: exch, Height: e.height()}
	d := e.stateDigest(v.id, int64(s.Index), user)
	s.userSig = signDigest(e.userKey, d)
	s.exchSig = signDigest(e.exchKey, d)
	v.states = append(v.states, s)
	return s
}

func (e *EthEngine) stateCall(fn string, s *ethState, userSig []byte) string {
	return calldata(fn+"(uint256,uint64,uint256,(uint8,bytes32,bytes32),(uint8,bytes32,bytes32))",
		wordInt(e.vault.id), wordU(int64(s.Index)), wordInt(toWei(s.UserSats)), sigWords(userSig), sigWords(s.exchSig))
}

const ruleSig = `ecrecover(state, userSig)     == user      // else "missing a valid user signature"
ecrecover(state, exchangeSig) == exchange  // else "missing a valid exchange signature"`

// ------------------------------------------------------------------ actions

func (e *EthEngine) Do(r ActionReq) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.tradeReady(); err != nil {
		return err
	}
	switch r.Action {
	case "faucet":
		return e.faucet()
	case "mine":
		return e.mine(r.N, r.Secs)
	case "lock":
		return e.lock(r.Sats)
	case "order":
		return e.order(r.Side, r.Sats)
	case "settle":
		return e.settle()
	case "exit":
		return e.requestExit(r.By)
	case "claim":
		return e.finalize()
	case "capacity":
		return e.addCapacity(r.Sats)
	case "cash":
		e.addTestCash(e.log)
		return nil
	case "steal":
		return e.steal()
	case "mode":
		return e.setMode(r.Mode)
	case "price":
		if err := priceOK(r.Price); err != nil {
			return err
		}
		e.price = r.Price
		return nil
	case "watchtower":
		e.userWT = r.On
		if r.On {
			e.log("info", "Your watchtower is on", "It submits your newest signed state if an older one shows up during an exit.", "")
		} else {
			e.log("warn", "Your watchtower is off", "Nobody will defend you if the exchange submits an old state during an exit.", "")
		}
		e.watchtower()
		return nil
	}
	return userErr("Unknown action.")
}

func (e *EthEngine) faucet() error {
	info := &TxInfo{Label: "Test faucet: 1 " + e.cfg.Info.Ticker + " to your wallet", Path: "Ordinary " + e.cfg.Info.Ticker + " transfer from a test account",
		Inputs: []IO{{Label: "Test faucet account", Sats: unit, Ref: e.faucetAddr}}, Outputs: []IO{{Label: "Your wallet", Sats: unit, Ref: e.userAddr}}}
	e.sendRaw(map[string]string{"from": e.faucetAddr, "to": e.userAddr, "value": "0x" + toWei(unit).Text(16)},
		info, "Received 1 test "+e.cfg.Info.Ticker, "Faucet payment refused")
	return nil
}

func (e *EthEngine) mine(n int, secs int64) error {
	if secs > 0 {
		// The time that's skipped has many blocks in it. What either side is
		// sending in during an exit gets into one of them, and so does the
		// answer to it: with one block for a whole day it would come too late.
		for i := 0; i < 4 && e.answering(); i++ {
			if _, err := e.call("evm_mine"); err != nil {
				return err
			}
			e.watchtower()
		}
		if _, err := e.call("evm_increaseTime", secs); err != nil {
			return err
		}
		if _, err := e.call("evm_mine"); err != nil {
			return err
		}
		e.log("info", "Skipped ahead "+describeHours(float64(secs)/60), "One block mined with the clock moved forward.", "")
	} else {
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
	}
	e.applyFunding()
	e.watchtower()
	return nil
}

const capacityFeeBps = 20 // 0.2% of the locked amount

func capacityFee(sats int64) int64 { return sats * capacityFeeBps / 10_000 }

// addCapacity asks the exchange to lock its own ETH in the vault.
func (e *EthEngine) addCapacity(sats int64) error {
	v := e.vault
	switch st := e.vaultStatus(); st {
	case "open":
	case "funding":
		return userErr("Your deposit hasn't confirmed yet. Mine a block first.")
	default:
		return userErr("Open a vault first, then ask for buying capacity.")
	}
	if e.mode == "offline" {
		return userErr("The exchange is offline and can't lock anything.")
	}
	if v.fundTx != "" && !v.fundDone && e.receipt(v.fundTx) == 0 {
		return userErr("The exchange's last deposit is still waiting for a block. Mine one, then ask for more.")
	}
	if sats < 100_000 || sats > 5*unit {
		return userErr("Ask for between 0.001 and 5 %s.", e.cfg.Info.Ticker)
	}
	fee := capacityFee(sats)
	if fee > v.latest().UserSats {
		return userErr("The fee (%s) is more than your share of the vault.", e.fmt(fee))
	}
	info := &TxInfo{Label: "Exchange locks " + e.fmt(sats) + " of buying capacity", Path: "fund(id): payable, exchange only, can be repeated",
		Script:  "fund(id)\nrequire(msg.sender == exchange)\nrequire(no exit in progress)\nexchangeDeposit += msg.value\namount += msg.value",
		Inputs:  []IO{{Label: "Exchange wallet", Sats: sats, Ref: e.exchAddr}},
		Outputs: []IO{{Label: "Vault #" + v.id.String() + " (exchange's side)", Sats: sats, Ref: e.contract}}}
	hash, err := e.send(e.exchAddr, toWei(sats), calldata("fund(uint256)", wordInt(v.id)), info,
		"The exchange is locking "+e.fmt(sats)+" in your vault", "The exchange's deposit was refused")
	if err != nil {
		return nil
	}
	v.fundTx, v.fundAmt, v.fundDone = hash, sats, false
	e.log("info", "Mine a block to confirm the exchange's deposit",
		fmt.Sprintf("Once it confirms, you'll both sign a new state that adds the capacity and charges the %s fee (0.2%%) from your share.", e.fmt(fee)), "")
	return nil
}

// applyFunding signs the new state once the exchange's deposit confirms.
func (e *EthEngine) applyFunding() {
	v := e.vault
	if v == nil || v.fundTx == "" || v.fundDone {
		return
	}
	switch e.receipt(v.fundTx) {
	case 1:
		v.fundDone = true
		v.exchDeposit += v.fundAmt
		v.amount += v.fundAmt
		fee := capacityFee(v.fundAmt)
		l := v.latest()
		s := e.newState(fmt.Sprintf("Exchange locked %s (fee %s)", e.fmt(v.fundAmt), e.fmt(fee)), l.UserSats-fee, l.ExchSats+v.fundAmt+fee)
		e.log("sign", fmt.Sprintf("You both signed state #%d: the exchange's %s is in the vault", s.Index, e.fmt(v.fundAmt)),
			fmt.Sprintf("You can now buy up to %s from the exchange. The %s fee came out of your share.", e.fmt(s.ExchSats), e.fmt(fee)), "")
	case -1:
		v.fundTx = ""
	}
}

func (e *EthEngine) lock(sats int64) error {
	if e.vault != nil && e.vault.closeTx == "" {
		return userErr("You already have an open vault. Settle or exit it first.")
	}
	if sats < 100_000 {
		return userErr("Lock at least 0.001 %s.", e.cfg.Info.Ticker)
	}
	bal := fromWei(e.balance(e.userAddr))
	if sats+100_000 > bal {
		return userErr("Your wallet holds %s, and you need a little extra for gas.", e.fmt(bal))
	}
	b, err := e.ethCall(calldata("nextId()"))
	if err != nil || len(b) < 32 {
		return errors.New("couldn't read the next vault number")
	}
	id := new(big.Int).SetBytes(b[:32])
	info := &TxInfo{Label: "Lock " + e.fmt(sats) + " into vault #" + id.String(),
		Path:   "open(exchange, exitDelay): payable",
		Script: fmt.Sprintf("open(exchange = %s, exitDelay = %d seconds)\nrequire(msg.value > 0)", e.exchAddr, e.cfg.ExitDelay),
		Inputs: []IO{{Label: "Your wallet", Sats: sats, Ref: e.userAddr}}, Outputs: []IO{{Label: "Vault #" + id.String() + " in the CastleVault contract", Sats: sats, Ref: e.contract}}}
	hash, err := e.send(e.userAddr, toWei(sats), calldata("open(address,uint64)", wordAddr(e.exchAddr), wordU(e.cfg.ExitDelay)),
		info, "Locked "+e.fmt(sats)+" into vault #"+id.String(), "Vault deposit refused")
	if err != nil {
		return nil
	}
	e.vault = &ethVault{id: id, amount: sats, userDeposit: sats, openTx: hash, exchLast: -1, userLast: -1}
	e.newState("Opening balance", sats, 0)
	e.log("sign", "You and the exchange signed state #0: you own the whole vault",
		"On "+e.cfg.Info.Name+" both sides sign every state, and the contract always prefers the newest one.", "")
	return nil
}

func (e *EthEngine) lockTrade()   { e.mu.Lock() }
func (e *EthEngine) unlockTrade() { e.mu.Unlock() }

func (e *EthEngine) tradeReady() error {
	if !e.ready {
		return userErr("The %s test chain is still starting up.", e.cfg.Info.Name)
	}
	return nil
}

// canTrade checks that an order of this size can go into the vault now. It
// doesn't look at cash: orders pay with cash, swaps pay with another coin.
func (e *EthEngine) canTrade(side string, sats int64) error {
	v := e.vault
	switch st := e.vaultStatus(); st {
	case "open":
	case "funding":
		return userErr("Your %s deposit hasn't confirmed yet. Mine a block first.", e.cfg.Info.Ticker)
	case "none", "closed", "closing":
		return userErr("Lock %s into a vault before trading.", e.cfg.Info.Ticker)
	default:
		return userErr("%s trading is frozen while an exit is in progress.", e.cfg.Info.Ticker)
	}
	if e.mode == "offline" {
		return userErr("The exchange is offline and isn't accepting %s orders.", e.cfg.Info.Ticker)
	}
	if sats <= 0 {
		return userErr("Enter an amount above zero.")
	}
	l := v.latest()
	switch side {
	case "sell":
		if sats > l.UserSats {
			return userErr("You only have %s in the vault to sell.", e.fmt(l.UserSats))
		}
	case "buy":
		if sats > l.ExchSats {
			if v.exchDeposit == 0 {
				return userErr("You can only buy back %s sold from this vault (%s). Ask the exchange to lock buying capacity to buy more.", e.cfg.Info.Ticker, e.fmt(l.ExchSats))
			}
			return userErr("The exchange's side of the vault holds %s, so that's the most you can buy. Ask for more buying capacity to buy more.", e.fmt(l.ExchSats))
		}
	default:
		return userErr("Unknown order side.")
	}
	return nil
}

// recordTrade signs the new state for an order canTrade accepted.
func (e *EthEngine) recordTrade(side string, sats int64, label string) {
	l := e.vault.latest()
	user, exch := l.UserSats-sats, l.ExchSats+sats
	if side == "buy" {
		user, exch = l.UserSats+sats, l.ExchSats-sats
	}
	s := e.newState(label, user, exch)
	e.log("sign", fmt.Sprintf("You signed state #%d with the order; the exchange signed it on the fill", s.Index),
		fmt.Sprintf("Yours: %s, owed to buyers: %s. State #%d now replaces every earlier state.", e.fmt(user), e.fmt(exch), s.Index), "")
}

func (e *EthEngine) order(side string, sats int64) error {
	if err := e.canTrade(side, sats); err != nil {
		return err
	}
	cost := orderCost(sats, e.price)
	var cash int64
	label := fmt.Sprintf("Sold %s at %s", e.fmt(sats), fmtPrice(e.price))
	if side == "buy" {
		var err error
		if cash, err = e.acct.spend(cost); err != nil {
			return err
		}
		label = fmt.Sprintf("Bought %s at %s", e.fmt(sats), fmtPrice(e.price))
	} else {
		cash = e.acct.add(cost)
	}
	e.recordTrade(side, sats, label)
	e.log("ok", label, fmt.Sprintf("Filled instantly on the order book. Cash balance: %s.", fmtUSD(cash)), "")
	return nil
}

func (e *EthEngine) payoutIO(user, exch int64) []IO {
	var out []IO
	if user > 0 {
		out = append(out, IO{Label: "Your wallet", Sats: user, Ref: e.userAddr})
	}
	if exch > 0 {
		out = append(out, IO{Label: "Exchange wallet", Sats: exch, Ref: e.exchAddr})
	}
	return out
}

func (e *EthEngine) settle() error {
	v := e.vault
	if st := e.vaultStatus(); st != "open" {
		if st == "funding" {
			return userErr("Your deposit hasn't confirmed yet. Mine a block first.")
		}
		return userErr("There's no open vault to settle.")
	}
	switch e.mode {
	case "offline":
		e.log("warn", "Settlement request got no answer", "The exchange is offline. Use Request exit to get your coins back without it.", "")
		return nil
	case "malicious":
		e.log("warn", "The exchange refused to settle", "Your route now is Request exit, which starts the 24-hour window.", "")
		return nil
	}
	l := v.latest()
	info := &TxInfo{Label: fmt.Sprintf("Cooperative settlement of state #%d", l.Index), Path: "settle(): both signatures on the latest state",
		Script: "settle(id, nonce, userAmount, userSig, exchangeSig)\nrequire(no exit in progress)\n" + ruleSig,
		Inputs: []IO{{Label: "Vault #" + v.id.String(), Sats: v.amount, Ref: e.contract}}, Outputs: e.payoutIO(l.UserSats, l.ExchSats)}
	// Both sign the separate settle message now, for the latest state only.
	d := e.settleDigest(v.id, int64(l.Index), l.UserSats)
	settle := &ethState{Index: l.Index, UserSats: l.UserSats, exchSig: signDigest(e.exchKey, d)}
	if hash, err := e.send(e.userAddr, nil, e.stateCall("settle", settle, signDigest(e.userKey, d)), info,
		"Settled: your share is on its way back", "Settlement refused"); err == nil {
		v.closeTx, v.closeKind = hash, "settled"
	}
	return nil
}

func (e *EthEngine) requestExit(by string) error {
	v := e.vault
	st := e.vaultStatus()
	if st == "funding" {
		return userErr("Your deposit hasn't confirmed yet. Mine a block first.")
	}
	if st != "open" {
		return userErr("There's no open vault to exit.")
	}
	from, who := e.userAddr, "You"
	if by == "exchange" {
		from, who = e.exchAddr, "The exchange"
	}
	info := &TxInfo{Label: "Exit request (" + strings.ToLower(who) + ")", Path: "requestExit(): starts the 24-hour window",
		Script: "requestExit(id)\nrequire(msg.sender == user || msg.sender == exchange)\nexitStart = block.timestamp",
		Inputs: []IO{{Label: "Vault #" + v.id.String(), Sats: v.amount, Ref: e.contract}}}
	if hash, err := e.send(from, nil, calldata("requestExit(uint256)", wordInt(v.id)), info,
		who+" requested an exit", "Exit request refused"); err == nil {
		v.exitTx = hash
		e.log("info", "The 24-hour window starts once this confirms",
			"During it, anyone can submit a state both sides signed, and only a newer state can replace an older one. After it, anyone can pay the vault out.", "")
	}
	return nil
}

func (e *EthEngine) finalize() error {
	v := e.vault
	if v == nil || v.exitTx == "" {
		return userErr("Request an exit first. The payout only works after the exit window.")
	}
	if v.closeTx != "" {
		return userErr("This vault is already closed.")
	}
	cv, _ := e.readVault()
	user := v.userDeposit
	if cv.hasBest {
		user = cv.bestUser
	}
	info := &TxInfo{Label: "Pay out after the exit window", Path: "finalize(): newest submitted state, or everything to you if none",
		Script: "finalize(id)\nrequire(block.timestamp >= exitStart + exitDelay)  // else \"the exit window is still running\"\nuserAmount = hasBest ? bestUser : userDeposit   // no state: each side gets its deposit back",
		Inputs: []IO{{Label: "Vault #" + v.id.String(), Sats: v.amount, Ref: e.contract}}, Outputs: e.payoutIO(user, v.amount-user)}
	if hash, err := e.send(e.userAddr, nil, calldata("finalize(uint256)", wordInt(v.id)), info,
		"The vault paid out after the window", "Payout refused"); err == nil {
		v.closeTx, v.closeKind = hash, "finalized"
		if !cv.hasBest {
			switch l := v.latest(); {
			case l.UserSats < v.userDeposit:
				e.log("warn", "Nobody submitted a state, so you kept "+e.cfg.Info.Ticker+" you had sold",
					"The exchange missed its window. This is why a real exchange must watch for exits around the clock.", "")
			case l.UserSats > v.userDeposit:
				e.log("warn", "Nobody submitted a state, so the "+e.cfg.Info.Ticker+" you bought went back to the exchange",
					"With no state submitted, each side gets its own deposit back. Your watchtower would have submitted your latest state.", "")
			}
		}
	}
	return nil
}

func (e *EthEngine) steal() error {
	v := e.vault
	if v == nil || v.closeTx != "" {
		return userErr("Open a vault first so the exchange has something to try to take.")
	}
	fake := &ethState{Index: len(v.states), UserSats: 0, ExchSats: v.amount}
	fake.exchSig = signDigest(e.exchKey, e.stateDigest(v.id, int64(fake.Index), 0))
	fn := "settle"
	if v.exitTx != "" {
		fn = "submitState"
	}
	info := &TxInfo{Label: "Exchange tries to take the vault", Path: fn + "(): a state paying the exchange everything, signed only by the exchange",
		Script: ruleSig, Inputs: []IO{{Label: "Vault #" + v.id.String(), Sats: v.amount, Ref: e.contract}}}
	e.send(e.exchAddr, nil, e.stateCall(fn, fake, fake.exchSig), info, "The exchange took the vault", "The exchange tried to take your coins alone")
	return nil
}

func (e *EthEngine) setMode(m string) error {
	switch m {
	case "honest":
		e.log("info", "Exchange is online and honest", "", "")
	case "offline":
		e.log("warn", "Exchange went offline", "It won't sign settlements or answer exits.", "")
	case "malicious":
		e.log("warn", "Exchange turned malicious", "It refuses to settle, and during an exit it submits whichever signed state pays it most.", "")
	default:
		return userErr("Unknown exchange mode.")
	}
	e.mode = m
	e.watchtower()
	return nil
}

func (e *EthEngine) submit(by string, s *ethState) string {
	v := e.vault
	from, who := e.exchAddr, "Exchange"
	if by == "user" {
		from, who = e.userAddr, "Your watchtower"
	}
	info := &TxInfo{Label: fmt.Sprintf("%s submits state #%d", who, s.Index),
		Path:   "submitState(): only a newer state can replace an older one",
		Script: "submitState(id, nonce, userAmount, userSig, exchangeSig)\nrequire(inside the exit window)\nrequire(nonce > bestNonce)  // else \"a newer state was already submitted\"\n" + ruleSig,
		Inputs: []IO{{Label: "Vault #" + v.id.String(), Sats: v.amount, Ref: e.contract}}}
	title := fmt.Sprintf("%s submitted state #%d", who, s.Index)
	if by == "exchange" && s != v.latest() {
		title = fmt.Sprintf("Malicious exchange submitted an OLD state (#%d, not #%d)", s.Index, v.latest().Index)
	}
	hash, _ := e.send(from, nil, e.stateCall("submitState", s, s.userSig), info, title, who+"'s state was refused")
	return hash
}

// answering says whether a state is on its way into a vault that's being left.
func (e *EthEngine) answering() bool {
	v := e.vault
	if v == nil || v.exitTx == "" || v.closeTx != "" {
		return false
	}
	return v.exchPend != "" && e.receipt(v.exchPend) == 0 || v.userPend != "" && e.receipt(v.userPend) == 0
}

// watchtower: both sides react to an exit in progress.
func (e *EthEngine) watchtower() {
	v := e.vault
	if v == nil || v.exitTx == "" || v.closeTx != "" || e.receipt(v.exitTx) != 1 {
		return
	}
	cv, err := e.readVault()
	if err != nil || cv.closed || e.chainTime() >= cv.exitStart+e.cfg.ExitDelay {
		return
	}
	latest := v.latest()
	if e.mode != "offline" {
		pick := latest
		if e.mode == "malicious" {
			for _, st := range v.states {
				if st.ExchSats > pick.ExchSats {
					pick = st
				}
			}
		}
		busy := v.exchPend != "" && e.receipt(v.exchPend) == 0
		if !busy && v.exchLast != pick.Index && (!cv.hasBest || int64(pick.Index) > cv.bestNonce) {
			v.exchLast = pick.Index
			v.exchPend = e.submit("exchange", pick)
		}
	}
	busy := v.userPend != "" && e.receipt(v.userPend) == 0
	exchCovering := v.exchPend != "" && e.receipt(v.exchPend) == 0 && v.exchLast >= latest.Index
	if e.userWT && !busy && !exchCovering && v.userLast != latest.Index {
		switch {
		case cv.hasBest && cv.bestNonce < int64(latest.Index):
			e.log("warn", fmt.Sprintf("Your watchtower spotted an old state (#%d) in the window", cv.bestNonce),
				fmt.Sprintf("It's submitting state #%d, which both sides signed later. The contract will replace the old one.", latest.Index), "")
			v.userLast = latest.Index
			v.userPend = e.submit("user", latest)
		case !cv.hasBest && latest.UserSats <= v.userDeposit && v.exchPend != "" && e.receipt(v.exchPend) == 0:
			// The exchange's submission is in the next block: answered then.
		case cv.needs(latest.Index, latest.UserSats, leastFor(v.states)):
			why := "Without it, the exchange could send in an older one that pays you less at the last moment, too late for an answer."
			if latest.UserSats > v.userDeposit {
				why = fmt.Sprintf("Without it, each side would just get its deposit back and you'd lose the %s you bought.", e.fmt(latest.UserSats-v.userDeposit))
			}
			e.log("info", "Your watchtower is submitting your latest state", why, "")
			v.userLast = latest.Index
			v.userPend = e.submit("user", latest)
		}
	}
}

// ------------------------------------------------------------------ snapshot

func (e *EthEngine) Snapshot() Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := Snapshot{Chain: e.cfg.Info, Available: e.available, Unavailable: e.unavailable,
		Ready: e.ready, Progress: e.progress, InitErr: e.initErr, Price: e.price, Mode: e.mode,
		CashCents: e.acct.Cash(), Events: e.shown(), Watchtower: e.userWT, HasUserWT: true}
	if !e.ready {
		return s
	}
	s.Height = e.height()
	now := e.chainTime()
	s.ChainTime = time.Unix(now, 0).UTC().Format("2 Jan 15:04 UTC")
	if r, err := e.call("eth_getBlockByNumber", "pending", false); err == nil {
		var b struct {
			Transactions []string `json:"transactions"`
		}
		json.Unmarshal(r, &b)
		s.Mempool = len(b.Transactions)
	}
	s.WalletSats = fromWei(e.balance(e.userAddr))
	shown := e.keyShown(e.userAddr)
	s.KeyShown = &shown
	s.ExchSats = fromWei(new(big.Int).Sub(e.balance(e.exchAddr), e.exchStart))
	for _, t := range e.txs {
		if t.Status == "mempool" {
			e.receipt(t.Txid)
		}
		s.Txs = append(s.Txs, t)
	}
	sort.Slice(s.Txs, func(i, j int) bool { return s.Txs[i].Seq > s.Txs[j].Seq })

	if v := e.vault; v != nil {
		vv := &VaultView{Status: e.vaultStatus(), Locked: v.amount, ExitSent: v.exitTx != "", BestState: -1, PublishedState: -1,
			CloseTxid: v.closeTx, CloseKind: v.closeKind, ClockTotal: e.cfg.ExitDelay, Address: e.contract + " (vault #" + v.id.String() + ")",
			Scripts: []Labelled{
				{"Settle now: both signatures on the same state", "settle(id, nonce, userAmount, userSig, exchangeSig)\n" + ruleSig},
				{"During the 24-hour exit window", "submitState(...)\nrequire(nonce > bestNonce)   // only a newer state wins"},
				{"After the window", "finalize(id)\npays the newest submitted state, or refunds each side its own deposit if nobody submitted one"},
				{"Buying capacity", "fund(id)   // exchange only, once\nlocks the exchange's coins in the vault so you can buy from it"},
			}}
		l := v.latest()
		vv.UserSats, vv.ExchSats = l.UserSats, l.ExchSats
		vv.UserDeposit, vv.ExchDeposit = v.userDeposit, v.exchDeposit
		vv.FundPending = v.fundTx != "" && !v.fundDone
		vv.Locked = v.amount
		for _, st := range v.states {
			vv.States = append(vv.States, StateView{Index: st.Index, Label: st.Label, UserSats: st.UserSats, ExchSats: st.ExchSats, Height: st.Height})
		}
		if v.exitTx != "" && e.receipt(v.exitTx) == 1 {
			if cv, err := e.readVault(); err == nil && cv.exitStart > 0 {
				vv.ClockStarted = true
				done := now - cv.exitStart
				if done > e.cfg.ExitDelay {
					done = e.cfg.ExitDelay
				}
				vv.ClockDone = done
				vv.ClockReady = done >= e.cfg.ExitDelay
				if cv.hasBest {
					vv.BestState = int(cv.bestNonce)
				}
			}
		}
		s.Vault = vv
	}
	return s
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

// recoverAddr returns the Ethereum address that made sig (r||s||v) over digest.
func recoverAddr(digest, sig []byte) string {
	if len(sig) != 65 {
		return ""
	}
	c := append([]byte{sig[64]}, sig[:64]...)
	pk, _, err := secpecdsa.RecoverCompact(c, digest)
	if err != nil {
		return ""
	}
	return "0x" + hex.EncodeToString(keccak(pk.SerializeUncompressed()[1:])[12:])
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
