package main

// Public EVM TEST networks for the separate programs:
//
//	go run . chains -network testnets
//
// (Solana's devnet works the same way: chain_sol_public.go.)
//
// Bitcoin runs on signet (chain_btc_signet.go) and the EVM chains on their public
// test networks: Sepolia, Polygon Amoy, Base Sepolia, BNB Chain testnet and
// Avalanche Fuji. Their coins have no value and come from public faucets.
//
//   - Nothing is mined here and there is no faucet button: blocks come by
//     themselves, and you send faucet coins to the addresses the programs show.
//   - Before anything else, the chains program asks each node which chain it
//     is on. A main network (real coins) is always refused, and so is any
//     chain that isn't the expected test network.
//   - Each program signs its own transactions (chain_evm_sign.go).
//   - The exchange puts the CastleVault contract on each network itself, once
//     its address has test coins, and tells the chains program where it is.
//     The wallet only uses a contract whose code it has checked is exactly
//     the CastleVault code built into this program.
//   - Reads from the public nodes are cached for a few seconds, so the pages
//     and watchtowers don't flood them.
//
// Test networks only. Not audited.

import (
	http "castlekeep-console/nethttp"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"
)

// ------------------------------------------------------------------ the safety check

// mainNets are chain IDs of main networks (real coins). They are refused
// whatever chain was asked for.
var mainNets = map[int64]string{
	1: "Ethereum", 10: "Optimism", 56: "BNB Chain", 100: "Gnosis", 137: "Polygon", 250: "Fantom",
	324: "zkSync", 8453: "Base", 42161: "Arbitrum", 43114: "Avalanche", 59144: "Linea", 534352: "Scroll",
}

var errMainnet = errors.New("main network")

// checkTestChain asks the node at url which chain it is on, and refuses
// anything but c's public test network.
func checkTestChain(url string, c evmChain) error {
	if c.ID == solID {
		return checkSolana(url, c)
	}
	e := &EthEngine{url: url}
	s, err := e.callStr("eth_chainId")
	if err != nil {
		return fmt.Errorf("no answer from %s: %v", url, err)
	}
	id := hexBig(s).Int64()
	if name, ok := mainNets[id]; ok || id == c.MainID {
		if name == "" {
			name = c.Name
		}
		return fmt.Errorf("%w: the node at %s is on %s's MAIN network (chain ID %d), where coins are real. Castlekeep only runs on test networks", errMainnet, url, name, id)
	}
	if id != c.ChainID {
		return fmt.Errorf("the node at %s is on chain ID %d, not %s (%d)", url, id, c.netName(), c.ChainID)
	}
	return nil
}

// ------------------------------------------------------------------ settings

// publicInfo is how the pages show a public EVM test network.
func publicInfo(c evmChain, exitDelay int64) ChainInfo {
	info := evmConfig(c, "", "", "").Info
	info.Name = c.netName()
	info.Public, info.Explorer = true, c.Explorer
	info.MineButtons = []MineButton{}
	info.DefaultLock, info.DefaultOrder = "0.01", "0.005"
	info.TestCash = true
	if c.ID == solID {
		info.Model = fmt.Sprintf("Solana's public test network (%s): blocks come by themselves several times a second, a payment counts once it can't be undone (about 15 seconds), and the coins have no value. "+
			"The CastleVault program: both sides sign every state, during an exit only a newer state can replace an older one, and the exchange can lock SOL so you can buy from it. "+
			"The exit window is %s.", c.Network, durText(exitDelay))
		return info
	}
	info.Model = fmt.Sprintf("%s's public test network (%s, chain ID %d): blocks come by themselves about every %s, and the coins have no value. "+
		"The CastleVault contract: both sides sign every state, during an exit only a newer state can replace an older one, and the exchange can lock %s so you can buy from it. "+
		"The exit window is %s.", c.Name, c.Network, c.ChainID, secsText(c.BlockSecs), c.Ticker, durText(exitDelay))
	return info
}

func secsText(s float64) string {
	if s == float64(int64(s)) {
		return fmt.Sprintf("%d seconds", int64(s))
	}
	return fmt.Sprintf("%.1f seconds", s)
}

// contractWord is what the people of a network call the code that holds the vaults.
func contractWord(chain string) string {
	if isSol(chain) {
		return "program"
	}
	return "contract"
}

// durText is a length of time in words, e.g. "1 hour" or "24 hours".
func durText(secs int64) string {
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

// parseExitWindow reads -exit-window: between 1 minute (the contract's
// minimum) and 24 hours.
func parseExitWindow(s string) (int64, error) {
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

// reads is the cache this engine uses: its own, or that of the engine it
// shares a node with (pqLight, usdLight), so neither asks what the other knows.
func (e *EthEngine) reads() *rpcCache {
	if e.shared != nil {
		return e.shared
	}
	return &e.cache
}

// How long reads are kept, and how often the setup steps run (tests shorten them).
var (
	cacheFor   = 4 * time.Second
	setupEvery = 5 * time.Second
	lookEvery  = 10 * time.Second

	sendAgainEvery = 30 * time.Second // how often a transaction that isn't in a block yet is looked for (lost)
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
	if v, ok := c.vals[key]; ok && time.Since(v.at) < cacheFor {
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

// allAtOnce asks a few nodes several things at the same time, before a
// program takes its lock, so what it does next finds the answers in the cache
// and a slow node doesn't hold up everyone else.
func allAtOnce(reads []func()) {
	var wg sync.WaitGroup
	room := make(chan struct{}, 8)
	for _, read := range reads {
		wg.Add(1)
		go func(read func()) {
			defer wg.Done()
			room <- struct{}{}
			read()
			<-room
		}(read)
	}
	wg.Wait()
}

// vaultLook reads a vault later, without the lock (the contract's address is
// noted now, while it's held).
func (e *EthEngine) vaultLook(id *big.Int) func() {
	if e.sol != nil {
		return func() { e.solVaultNow(id) }
	}
	contract, data := e.contract, vaultRead(id)
	return func() { e.ethCallTo(contract, data) }
}

// evmWarm: what the wallet's next tick looks at on the public networks.
// (The exchange and the watchtower: app_look_ahead.go.)
func (w *Wallet) evmWarm() {
	var reads []func()
	w.mu.Lock()
	for _, we := range w.evm {
		if c := we.c; c.public && we.vault != nil && we.vault.closed == "" {
			reads = append(reads, func() { c.chainTime() }, we.cv(we.vault).vaultLook(we.vault.id))
		}
	}
	w.mu.Unlock()
	allAtOnce(reads)
}

// forPage: between forPage(true) and forPage(false), a read the node doesn't
// answer gives the last answer there was, so the page keeps showing your
// coins instead of zero. The second call says how old the oldest of those
// is (zero time: the node answered everything). Only the page may use them:
// what the programs decide on is never older than cacheFor.
func (c *rpcCache) forPage(on bool) (oldest time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	oldest = c.showed
	c.page, c.showed = on, time.Time{}
	return oldest
}

// publicClient gives up on a public node sooner than rpcClient.
var publicClient = &http.Client{Timeout: 10 * time.Second}

// A node that hung once, or didn't answer twice in a row, is left alone for a
// while: nodeRest, longer each time, up to six times that.
var nodeRest = 10 * time.Second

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
		c.until = time.Now().Add(nodeRest * time.Duration(min(c.fails, 6)))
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

func (c *rpcCache) setFinal(on bool, hash string, r int) {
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

// codeOK reports whether addr holds exactly the CastleVault code built into
// this program (the code a deployment leaves on the chain is part of the
// compiled .bin).
// (CastleVaultUSD's for the engine that's for dollars.)
func (e *EthEngine) codeOK(addr string) bool { return e.codeIs(addr, e.vaultBin()) }

// deploy sends a contract (bin: castleVaultBin or castleVaultPQBin) from addr
// (signed here). It returns the transaction hash.
func (e *EthEngine) deploy(from, bin string) (string, error) {
	tx := map[string]string{"from": from, "data": "0x" + strings.TrimSpace(bin)}
	gas, err := e.callStr("eth_estimateGas", tx, "latest")
	if err != nil {
		return "", err
	}
	tx["gas"] = "0x" + mulDiv(hexBig(gas), 13, 10).Text(16)
	k := e.signerFor(from)
	if k == nil {
		return "", errors.New("no key to sign the deployment with")
	}
	return e.sendSigned(tx, k, nil)
}

// createdAt is the address of the contract a deployment made ("" if none).
func (e *EthEngine) createdAt(hash string) string {
	r, err := e.call("eth_getTransactionReceipt", hash)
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

// publicEVM is one public EVM test network as the chains program reports it.
// It runs no node: it checks the public node, and keeps the contract address
// the exchange reports once it has checked the code there.
type publicEVM struct {
	c     evmChain
	url   string
	delay int64
	file  string

	mu         sync.Mutex
	ready      bool
	progress   string
	contract   string
	pqContract string
	usd        string // CastleVaultUSD (Ethereum only)
	old, oldPQ string // the contracts before the first two (chain_evm_versions.go)
}

func startPublicEVM(c evmChain, url string, delay int64, file string) *publicEVM {
	p := &publicEVM{c: c, url: url, delay: delay, file: file, progress: "Connecting to " + c.Network + "…"}
	go p.check()
	return p
}

func (p *publicEVM) check() {
	for try := 1; ; try++ {
		err := checkTestChain(p.url, p.c)
		p.mu.Lock()
		if err == nil {
			p.ready, p.progress = true, "Ready"
			if p.c.ID != solID {
				p.old, p.oldPQ = keptOld(p.file) // chain_evm_versions.go
			}
			if saved := keptContract(p.file); saved != "" && p.light().codeOK(saved) {
				p.contract = saved
			}
			if saved := keptPQContract(p.file); saved != "" && p.light().pqCodeOK(saved) {
				p.pqContract = saved
			}
			if saved := keptUSDContract(p.file); saved != "" && usdOn(p.c.ID) != "" && usdLight(p.light(), saved).codeOK(saved) {
				p.usd = saved
			}
			p.mu.Unlock()
			fmt.Printf("%s: connected (%s).\n", p.c.netName(), p.url)
			return
		}
		if errors.Is(err, errMainnet) || try >= 4 {
			p.progress = "Failed: " + err.Error()
			p.mu.Unlock()
			fmt.Printf("%s left out: %v\n", p.c.netName(), err)
			return
		}
		p.progress = fmt.Sprintf("Can't reach %s yet (%v). Trying again…", p.c.Network, err)
		p.mu.Unlock()
		time.Sleep(10 * time.Second)
	}
}

func (p *publicEVM) light() *EthEngine {
	return lightFor(p.c.ID, EthEndpoint{URL: p.url, Public: true})
}

func (p *publicEVM) status() ChainStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	cs := ChainStatus{ID: p.c.ID, RPC: p.url, Progress: p.progress, Ready: p.ready, Network: "public"}
	if p.ready {
		cs.Eth = &EthEndpoint{URL: p.url, Contract: p.contract, PQContract: p.pqContract, USDContract: p.usd, OldContract: p.old, OldPQ: p.oldPQ, ChainID: fmt.Sprint(p.c.ChainID), ExitDelay: p.delay,
			SignLocally: true, Public: true}
	}
	return cs
}

// register keeps the contract addresses the exchange reports, after checking
// the code there. (at.PQ, at.USD: "" if the exchange has none yet.)
func (p *publicEVM) register(at evmContracts) error {
	addr, pq, usd := at.Main, at.PQ, at.USD
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.ready {
		return userErr("%s isn't connected yet.", p.c.Network)
	}
	changed := false
	if !strings.EqualFold(addr, p.contract) {
		if !p.light().codeOK(addr) {
			return userErr("There's no CastleVault2 %s (this version's code) at %s on %s.", contractWord(p.c.ID), addr, p.c.Network)
		}
		if p.contract != "" {
			fmt.Printf("%s: the exchange moved to a new %s at %s (was %s).\n", p.c.netName(), contractWord(p.c.ID), addr, p.contract)
		}
		p.contract, changed = addr, true
		fmt.Printf("%s: CastleVault %s at %s\n", p.c.netName(), contractWord(p.c.ID), addr)
	}
	if pq != "" && !strings.EqualFold(pq, p.pqContract) {
		if !p.light().pqCodeOK(pq) {
			return userErr("There's no CastleVaultPQ2 contract (this version's code) at %s on %s.", pq, p.c.Network)
		}
		p.pqContract, changed = pq, true
		fmt.Printf("%s: CastleVaultPQ2 (quantum-resistant) contract at %s\n", p.c.netName(), pq)
	}
	if usd != "" && !strings.EqualFold(usd, p.usd) {
		if usdOn(p.c.ID) == "" || !usdLight(p.light(), usd).codeOK(usd) {
			return userErr("There's no CastleVaultUSD %s (this version's code) at %s on %s.", contractWord(p.c.ID), usd, p.c.Network)
		}
		p.usd, changed = usd, true
		fmt.Printf("%s: CastleVaultUSD (dollars) %s at %s\n", p.c.netName(), contractWord(p.c.ID), usd)
	}
	if changed {
		if err := saveContract(p.file, evmContracts{p.contract, p.pqContract, p.usd, p.old, p.oldPQ}); err != nil {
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

func (r ContractReq) contracts() evmContracts {
	return evmContracts{Main: r.Address, PQ: r.PQ, USD: r.USD}
}

// ------------------------------------------------------------------ the exchange

// evmSetup puts the contracts on a public network once the exchange's
// address has test coins (CastleVault2 first, then CastleVaultPQ2 and, on the
// networks with dollars, CastleVaultUSD), and tells the chains program where they are
// (x.mu held).
func (x *Exchange) evmSetup(xe *xEth) {
	if !xe.c.public {
		return
	}
	if xe.c.sol != nil {
		x.solSetup(xe)
		return
	}
	have := evmContracts{Main: xe.c.contract, PQ: xe.q.contract}
	usd := x.evm[usdOn(xe.id)]
	if usd != nil {
		have.USD = usd.c.contract
	}
	if have.Main != "" {
		if xe.announced != have && xe.announce != nil && time.Since(xe.lastTry) >= 2*setupEvery {
			xe.lastTry = time.Now()
			if err := xe.announce(have); err == nil {
				xe.announced = have
			}
		}
		if have.PQ != "" && (usd == nil || have.USD != "") {
			return
		}
	}
	// The contract to put on the network next.
	c, bin, name := xe.c, castleVaultBin, "CastleVault2"
	if have.PQ != "" && have.Main != "" {
		c, bin, name = usd.c, castleVaultUSDBin, "CastleVaultUSD (dollars)"
	} else if have.Main != "" {
		c, bin, name = xe.q, castleVaultPQBin, "CastleVaultPQ2 (quantum-resistant)"
	}
	if time.Since(xe.lastTry) < setupEvery {
		return
	}
	xe.lastTry = time.Now()
	if xe.deployTx != "" {
		switch xe.c.receipt(xe.deployTx) {
		case 0:
			if !xe.c.lost(xe.deployTx) {
				return
			}
		case 1:
			if addr := xe.c.createdAt(xe.deployTx); addr != "" && c.codeIs(addr, bin) {
				c.contract, xe.setupNote, xe.deployTx = addr, "", ""
				fmt.Printf("%s: the exchange put the %s contract at %s\n", evmName(xe.id), name, addr)
				xe.lastTry = time.Time{}
				return
			}
		}
		xe.deployTx = "" // failed: try again
		return
	}
	if xe.lookup != nil {
		// One contract for all the exchanges: use the one another exchange put there.
		at := xe.lookup()
		addr := at.Main
		if c == xe.q {
			addr = at.PQ
		} else if c.dollars {
			addr = at.USD
		}
		if addr != "" && c.codeIs(addr, bin) {
			c.contract, xe.setupNote, xe.lastTry = addr, "", time.Time{}
			fmt.Printf("%s: using the %s contract at %s\n", evmName(xe.id), name, addr)
			return
		}
	}
	if fromWei(xe.c.balance(xe.addr)) == 0 {
		xe.setupNote = "Waiting for test coins at the address above, to put the contract on this network."
		return
	}
	hash, err := xe.c.deploy(xe.addr, bin)
	if err != nil {
		note := "Couldn't put the " + name + " contract on the network yet: " + revertReason(err)
		if note != xe.setupNote {
			fmt.Printf("%s: %s\n", evmName(xe.id), note)
		}
		xe.setupNote, xe.lastTry = note, time.Now().Add(5*setupEvery) // try again in about 30 s
		return
	}
	xe.deployTx = hash
	xe.setupNote = "Putting the " + name + " contract on the network (transaction " + hash + ")."
	fmt.Printf("%s: putting the %s contract on the network (transaction %s)\n", evmName(xe.id), name, hash)
}

// ------------------------------------------------------------------ the wallet

// evmSetup finds and checks the contracts on a public network (w.mu held).
func (w *Wallet) evmSetup(we *wEth) {
	if isUSD(we.id) {
		w.usdSetup(we)
		return
	}
	if we.c.sol != nil {
		we.qChecked = true // there's no quantum-resistant one on Solana
	}
	if !we.c.public || (we.checked && we.qChecked) {
		return
	}
	if time.Since(we.lastLook) < lookEvery {
		return
	}
	we.lastLook = time.Now()
	if we.c.sol != nil {
		if err := we.c.solNet(); err != nil {
			if !nodeQuiet(err) {
				we.setupNote = "Your wallet doesn't use Solana here: " + err.Error() + "."
			}
			return
		}
	}
	addr, pq := we.c.contract, we.q.contract
	if (addr == "" || pq == "") && we.lookup != nil {
		at := we.lookup()
		if addr == "" {
			addr = at.Main
		}
		if pq == "" {
			pq = at.PQ
		}
	}
	if !we.qChecked && pq != "" {
		if we.q.pqCodeOK(pq) {
			we.q.contract, we.qChecked = pq, true
		} else {
			we.q.contract = ""
		}
	}
	if we.checked {
		return
	}
	if addr == "" {
		we.setupNote = "The exchange hasn't put the " + contractWord(we.id) + " on this network yet. It does that by itself once its address has test coins."
		return
	}
	if !we.c.codeOK(addr) {
		we.c.contract = ""
		we.setupNote = "The " + contractWord(we.id) + " at " + addr + " isn't this version's CastleVault code, so your wallet won't use it."
		return
	}
	we.c.contract, we.checked, we.setupNote = addr, true, ""
}

// lookupContract asks the chains program for a network's contract addresses.
func lookupContract(chains, id string) func() evmContracts {
	return func() evmContracts {
		var st []ChainStatus
		if call(chains, "/chains", empty{}, &st) != nil {
			return evmContracts{}
		}
		for _, c := range st {
			if c.ID == id && c.Eth != nil {
				return evmContracts{c.Eth.Contract, c.Eth.PQContract, c.Eth.USDContract, c.Eth.OldContract, c.Eth.OldPQ}
			}
		}
		return evmContracts{}
	}
}

// announceContract tells the chains program where the exchange put the contracts.
func announceContract(chains, id string) func(evmContracts) error {
	return func(at evmContracts) error {
		return call(chains, "/contract", ContractReq{id, at.Main, at.PQ, at.USD}, nil)
	}
}

func mulDiv(x *big.Int, m, d int64) *big.Int {
	return new(big.Int).Div(new(big.Int).Mul(x, big.NewInt(m)), big.NewInt(d))
}
