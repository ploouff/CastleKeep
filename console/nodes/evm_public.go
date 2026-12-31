package nodes

// Public EVM TEST networks for the separate programs:
//
//	go run . chains -network testnets
//
// (Solana's devnet works the same way: nodes/sol_public.go.)
//
// Bitcoin runs on signet (wallet/btc_signet.go) and the EVM chains on their public
// test networks: Sepolia, Polygon Amoy, Base Sepolia, BNB Chain testnet and
// Avalanche Fuji. Their coins have no value and come from public faucets.
//
//   - Nothing is mined here and there is no faucet button: blocks come by
//     themselves, and you send faucet coins to the addresses the programs show.
//   - Before anything else, the chains program asks each node which chain it
//     is on. A main network (real coins) is always refused, and so is any
//     chain that isn't the expected test network.
//   - Each program signs its own transactions (nodes/evm_sign.go).
//   - The exchange puts the CastleVault contract on each network itself, once
//     its address has test coins, and tells the chains program where it is.
//     The wallet only uses a contract whose code it has checked is exactly
//     the CastleVault code built into this program.
//   - Reads from the public nodes are cached for a few seconds, so the pages
//     and watchtowers don't flood them.
//
// Test networks only. Not audited.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/talk"
)

// ------------------------------------------------------------------ the safety check

// MainNets are chain IDs of main networks (real coins). They are refused
// whatever chain was asked for.
var MainNets = map[int64]string{
	1: "Ethereum", 10: "Optimism", 56: "BNB Chain", 100: "Gnosis", 137: "Polygon", 250: "Fantom",
	324: "zkSync", 8453: "Base", 42161: "Arbitrum", 43114: "Avalanche", 59144: "Linea", 534352: "Scroll",
}

var ErrMainnet = errors.New("main network")

// CheckTestChain asks the node at url which chain it is on, and refuses
// anything but c's public test network.
func CheckTestChain(url string, c evmChain) error {
	if c.ID == basics.SolID {
		return checkSolana(url, c)
	}
	e := &EthEngine{URL: url}
	s, err := e.CallStr("eth_chainId")
	if err != nil {
		return fmt.Errorf("no answer from %s: %v", url, err)
	}
	id := HexBig(s).Int64()
	if name, ok := MainNets[id]; ok || id == c.MainID {
		if name == "" {
			name = c.Name
		}
		return fmt.Errorf("%w: the node at %s is on %s's MAIN network (chain ID %d), where coins are real. Castlekeep only runs on test networks", ErrMainnet, url, name, id)
	}
	if id != c.ChainID {
		return fmt.Errorf("the node at %s is on chain ID %d, not %s (%d)", url, id, c.NetName(), c.ChainID)
	}
	return nil
}

// ------------------------------------------------------------------ settings

// PublicInfo is how the pages show a public EVM test network.
func PublicInfo(c evmChain, exitDelay int64) talk.ChainInfo {
	info := EVMConfig(c, "", "", "").Info
	info.Name = c.NetName()
	info.Public, info.Explorer = true, c.Explorer
	info.MineButtons = []talk.MineButton{}
	info.DefaultLock, info.DefaultOrder = "0.01", "0.005"
	info.TestCash = true
	if c.ID == basics.SolID {
		info.Model = fmt.Sprintf("Solana's public test network (%s): blocks come by themselves several times a second, a payment counts once it can't be undone (about 15 seconds), and the coins have no value. "+
			"The CastleVault program: both sides sign every state, during an exit only a newer state can replace an older one, and the exchange can lock SOL so you can buy from it. "+
			"The exit window is %s.", c.Network, DurText(exitDelay))
		return info
	}
	info.Model = fmt.Sprintf("%s's public test network (%s, chain ID %d): blocks come by themselves about every %s, and the coins have no value. "+
		"The CastleVault contract: both sides sign every state, during an exit only a newer state can replace an older one, and the exchange can lock %s so you can buy from it. "+
		"The exit window is %s.", c.Name, c.Network, c.ChainID, secsText(c.BlockSecs), c.Ticker, DurText(exitDelay))
	return info
}

func secsText(s float64) string {
	if s == float64(int64(s)) {
		return fmt.Sprintf("%d seconds", int64(s))
	}
	return fmt.Sprintf("%.1f seconds", s)
}

// ContractWord is what the people of a network call the code that holds the vaults.
func ContractWord(chain string) string {
	if IsSol(chain) {
		return "program"
	}
	return "contract"
}

// DurText is a length of time in words, e.g. "1 hour" or "24 hours".
func DurText(secs int64) string {
	switch {
	case secs%3600 == 0:
		if secs == 3600 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", secs/3600)
	case secs%60 == 0:
		if secs == 60 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", secs/60)
	}
	return fmt.Sprintf("%d seconds", secs)
}

// ParseExitWindow reads -exit-window: between 1 minute (the contract's
// minimum) and 24 hours.
func ParseExitWindow(s string) (int64, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("-exit-window: write it like 1h, 30m or 24h")
	}
	if d < time.Minute || d > 24*time.Hour {
		return 0, fmt.Errorf("-exit-window must be between 1m and 24h")
	}
	return int64(d / time.Second), nil
}

// ------------------------------------------------------------------ cached reads

// rpcCache keeps the answers to read-only calls for a few seconds, and the
// final result of finished transactions for good.
type rpcCache struct {
	mu   sync.Mutex
	vals map[string]cached

	// for the page, while the node doesn't answer
	last   map[string]cached // the newest answer to each read, however old
	showed time.Time         // forPage is on: the oldest of those it had to use
	page   bool

	fails int       // requests in a row without an answer
	until time.Time // the node isn't asked before then

	done map[string]int
}

type cached struct {
	at  time.Time
	val json.RawMessage
}

// Reads is the cache this engine uses: its own, or that of the engine it
// shares a node with (PQLight, USDLight), so neither asks what the other knows.
func (e *EthEngine) Reads() *rpcCache {
	if e.shared != nil {
		return e.shared
	}
	return &e.Cache
}

// How long reads are kept, and how often the setup steps run (tests shorten them).
var (
	CacheFor   = 4 * time.Second
	SetupEvery = 5 * time.Second
	LookEvery  = 10 * time.Second

	SendAgainEvery = 30 * time.Second // how often a transaction that isn't in a block yet is looked for (lost)
)

// minTip is the least a transaction offers the block makers on a public test
// network (0.05 gwei per unit of gas). A node may suggest almost nothing, and
// then a busy block leaves the transaction out.
var minTip = big.NewInt(50_000_000)

var cachedMethods = map[string]bool{
	"eth_blockNumber": true, "eth_getBlockByNumber": true, "eth_getBalance": true, "eth_call": true,
	"eth_getCode": true, "eth_chainId": true, "eth_gasPrice": true, "eth_maxPriorityFeePerGas": true,
	"getAccountInfo": true, "getBalance": true, "getProgramAccounts": true, // Solana's
}

func (c *rpcCache) get(method string, params []any, fetch func() (json.RawMessage, error)) (json.RawMessage, error) {
	if !cachedMethods[method] {
		return fetch()
	}
	b, _ := json.Marshal(params)
	key := method + string(b)
	c.mu.Lock()
	if v, ok := c.vals[key]; ok && time.Since(v.at) < CacheFor {
		c.mu.Unlock()
		return v.val, nil
	}
	c.mu.Unlock()
	val, err := fetch()
	c.mu.Lock()
	defer c.mu.Unlock()
	var quiet nodeErr
	if errors.As(err, &quiet) && c.page {
		if v, ok := c.last[key]; ok {
			if c.showed.IsZero() || v.at.Before(c.showed) {
				c.showed = v.at
			}
			return v.val, nil
		}
		if c.showed.IsZero() {
			c.showed = time.Now()
		}
	}
	if err != nil {
		return nil, err
	}
	if c.vals == nil || len(c.vals) > 500 {
		c.vals = map[string]cached{}
	}
	if c.last == nil || len(c.last) > 200 {
		c.last = map[string]cached{}
	}
	c.vals[key] = cached{time.Now(), val}
	c.last[key] = c.vals[key]
	return val, nil
}

// VaultLook reads a vault later, without the lock (the contract's address is
// noted now, while it's held).
func (e *EthEngine) VaultLook(id *big.Int) func() {
	if e.Sol != nil {
		return func() { e.solVaultNow(id) }
	}
	contract, data := e.Contract, VaultRead(id)
	return func() { e.EthCallTo(contract, data) }
}

// ForPage: between forPage(true) and forPage(false), a read the node doesn't
// answer gives the last answer there was, so the page keeps showing your
// coins instead of zero. The second call says how old the oldest of those
// is (zero time: the node answered everything). Only the page may use them:
// what the programs decide on is never older than CacheFor.
func (c *rpcCache) ForPage(on bool) (oldest time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	oldest = c.showed
	c.page, c.showed = on, time.Time{}
	return oldest
}

// PublicClient gives up on a public node sooner than RPCClient.
var PublicClient = &http.Client{Timeout: 10 * time.Second}

// A node that hung once, or didn't answer twice in a row, is left alone for a
// while: NodeRest, longer each time, up to six times that.
var NodeRest = 10 * time.Second

var errNodeQuiet = nodeErr{errors.New("the network's public node isn't answering right now; it's tried again in a few seconds")}

func (c *rpcCache) resting() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Before(c.until)
}

func (c *rpcCache) answered(err error, took time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var quiet nodeErr
	if !errors.As(err, &quiet) {
		c.fails = 0
		return
	}
	if c.fails++; c.fails > 1 || took > 5*time.Second {
		c.until = time.Now().Add(NodeRest * time.Duration(min(c.fails, 6)))
	}
}

// forget drops the cached reads, after this program sent a transaction.
func (c *rpcCache) forget() {
	c.mu.Lock()
	c.vals = nil
	c.mu.Unlock()
}

func (c *rpcCache) final(hash string) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.done[hash]
	return r, ok
}

func (c *rpcCache) SetFinal(on bool, hash string, r int) {
	if !on {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done == nil {
		c.done = map[string]int{}
	}
	c.done[hash] = r
}

// ------------------------------------------------------------------ the contract

// CodeOK reports whether addr holds exactly the CastleVault code built into
// this program (the code a deployment leaves on the chain is part of the
// compiled .bin).
// (CastleVaultUSD's for the engine that's for dollars.)
func (e *EthEngine) CodeOK(addr string) bool { return e.CodeIs(addr, e.VaultBin()) }

// Deploy sends a contract (bin: CastleVaultBin or CastleVaultPQBin) from addr
// (signed here). It returns the transaction hash.
func (e *EthEngine) Deploy(from, bin string) (string, error) {
	tx := map[string]string{"from": from, "data": "0x" + strings.TrimSpace(bin)}
	gas, err := e.CallStr("eth_estimateGas", tx, "latest")
	if err != nil {
		return "", err
	}
	tx["gas"] = "0x" + MulDiv(HexBig(gas), 13, 10).Text(16)
	k := e.signerFor(from)
	if k == nil {
		return "", errors.New("no key to sign the deployment with")
	}
	return e.sendSigned(tx, k, nil)
}

// CreatedAt is the address of the contract a deployment made ("" if none).
func (e *EthEngine) CreatedAt(hash string) string {
	r, err := e.Call("eth_getTransactionReceipt", hash)
	if err != nil {
		return ""
	}
	var rc struct {
		ContractAddress string `json:"contractAddress"`
	}
	json.Unmarshal(r, &rc)
	return rc.ContractAddress
}

// ------------------------------------------------------------------ the chains program

// PublicEVM is one public EVM test network as the chains program reports it.
// It runs no node: it checks the public node, and keeps the contract address
// the exchange reports once it has checked the code there.
type PublicEVM struct {
	C     evmChain
	url   string
	delay int64
	File  string

	mu         sync.Mutex
	ready      bool
	progress   string
	contract   string
	pqContract string
	usd        string // CastleVaultUSD (Ethereum only)
	old, oldPQ string // the contracts before the first two (nodes/evm_versions.go)
}

func StartPublicEVM(c evmChain, url string, delay int64, file string) *PublicEVM {
	p := &PublicEVM{C: c, url: url, delay: delay, File: file, progress: "Connecting to " + c.Network + "…"}
	go p.check()
	return p
}

func (p *PublicEVM) check() {
	for try := 1; ; try++ {
		err := CheckTestChain(p.url, p.C)
		p.mu.Lock()
		if err == nil {
			p.ready, p.progress = true, "Ready"
			if p.C.ID != basics.SolID {
				p.old, p.oldPQ = KeptOld(p.File) // nodes/evm_versions.go
			}
			if saved := KeptContract(p.File); saved != "" && p.light().CodeOK(saved) {
				p.contract = saved
			}
			if saved := KeptPQContract(p.File); saved != "" && p.light().PQCodeOK(saved) {
				p.pqContract = saved
			}
			if saved := KeptUSDContract(p.File); saved != "" && USDOn(p.C.ID) != "" && USDLight(p.light(), saved).CodeOK(saved) {
				p.usd = saved
			}
			p.mu.Unlock()
			fmt.Printf("%s: connected (%s).\n", p.C.NetName(), p.url)
			return
		}
		if errors.Is(err, ErrMainnet) || try >= 4 {
			p.progress = "Failed: " + err.Error()
			p.mu.Unlock()
			fmt.Printf("%s left out: %v\n", p.C.NetName(), err)
			return
		}
		p.progress = fmt.Sprintf("Can't reach %s yet (%v). Trying again…", p.C.Network, err)
		p.mu.Unlock()
		time.Sleep(10 * time.Second)
	}
}

func (p *PublicEVM) light() *EthEngine {
	return LightFor(p.C.ID, EthEndpoint{URL: p.url, Public: true})
}

func (p *PublicEVM) Status() ChainStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	cs := ChainStatus{ID: p.C.ID, RPC: p.url, Progress: p.progress, Ready: p.ready, Network: "public"}
	if p.ready {
		cs.Eth = &EthEndpoint{URL: p.url, Contract: p.contract, PQContract: p.pqContract, USDContract: p.usd, OldContract: p.old, OldPQ: p.oldPQ, ChainID: fmt.Sprint(p.C.ChainID), ExitDelay: p.delay,
			SignLocally: true, Public: true}
	}
	return cs
}

// Register keeps the contract addresses the exchange reports, after checking
// the code there. (at.PQ, at.USD: "" if the exchange has none yet.)
func (p *PublicEVM) Register(at EVMContracts) error {
	addr, pq, usd := at.Main, at.PQ, at.USD
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.ready {
		return basics.UserErr("%s isn't connected yet.", p.C.Network)
	}
	changed := false
	if !strings.EqualFold(addr, p.contract) {
		if !p.light().CodeOK(addr) {
			return basics.UserErr("There's no CastleVault2 %s (this version's code) at %s on %s.", ContractWord(p.C.ID), addr, p.C.Network)
		}
		if p.contract != "" {
			fmt.Printf("%s: the exchange moved to a new %s at %s (was %s).\n", p.C.NetName(), ContractWord(p.C.ID), addr, p.contract)
		}
		p.contract, changed = addr, true
		fmt.Printf("%s: CastleVault %s at %s\n", p.C.NetName(), ContractWord(p.C.ID), addr)
	}
	if pq != "" && !strings.EqualFold(pq, p.pqContract) {
		if !p.light().PQCodeOK(pq) {
			return basics.UserErr("There's no CastleVaultPQ2 contract (this version's code) at %s on %s.", pq, p.C.Network)
		}
		p.pqContract, changed = pq, true
		fmt.Printf("%s: CastleVaultPQ2 (quantum-resistant) contract at %s\n", p.C.NetName(), pq)
	}
	if usd != "" && !strings.EqualFold(usd, p.usd) {
		if USDOn(p.C.ID) == "" || !USDLight(p.light(), usd).CodeOK(usd) {
			return basics.UserErr("There's no CastleVaultUSD %s (this version's code) at %s on %s.", ContractWord(p.C.ID), usd, p.C.Network)
		}
		p.usd, changed = usd, true
		fmt.Printf("%s: CastleVaultUSD (dollars) %s at %s\n", p.C.NetName(), ContractWord(p.C.ID), usd)
	}
	if changed {
		if err := SaveContract(p.File, EVMContracts{p.contract, p.pqContract, p.usd, p.old, p.oldPQ}); err != nil {
			fmt.Println("Couldn't save the contract address:", err)
		}
	}
	return nil
}

// ContractReq tells the chains program where the exchange put the contracts.
type ContractReq struct {
	Chain, Address string
	PQ             string `json:",omitempty"` // CastleVaultPQ2
	USD            string `json:",omitempty"` // CastleVaultUSD
}

func (r ContractReq) Contracts() EVMContracts {
	return EVMContracts{Main: r.Address, PQ: r.PQ, USD: r.USD}
}

// LookupContract asks the chains program for a network's contract addresses.
func LookupContract(chains, id string) func() EVMContracts {
	return func() EVMContracts {
		var st []ChainStatus
		if door.Call(chains, "/chains", talk.Empty{}, &st) != nil {
			return EVMContracts{}
		}
		for _, c := range st {
			if c.ID == id && c.Eth != nil {
				return EVMContracts{c.Eth.Contract, c.Eth.PQContract, c.Eth.USDContract, c.Eth.OldContract, c.Eth.OldPQ}
			}
		}
		return EVMContracts{}
	}
}

// AnnounceContract tells the chains program where the exchange put the contracts.
func AnnounceContract(chains, id string) func(EVMContracts) error {
	return func(at EVMContracts) error {
		return door.Call(chains, "/contract", ContractReq{id, at.Main, at.PQ, at.USD}, nil)
	}
}

func MulDiv(x *big.Int, m, d int64) *big.Int {
	return new(big.Int).Div(new(big.Int).Mul(x, big.NewInt(m)), big.NewInt(d))
}
