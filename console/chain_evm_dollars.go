package main

// Dollars in a vault (separate programs + browser wallet): the contract side.
// contract/CastleVaultUSD.sol has CastleVault's rules, states and messages,
// but holds a test dollar token instead of ETH. The vault contract makes the
// token itself, so one address says where both are. (Solana has a program
// that does the same: chain_sol_dollars.go.)
//
// To the rest of the programs dollars are one more coin on each network that
// has them, worth $1: "usd" on Ethereum, "usdbase" on Base (usdNets). Both
// programs keep it in their EVM coins next to the network's own, with the same
// key, address, node and waiting transactions, but its own contract. It isn't
// one of evmChains, since it has no chain of its own (the Sepolia test
// networks on a server). vault_dollars.go has the rest.
//
// The token is made up and anyone can make more: it's worth nothing.
//
// Test networks only. Not audited.

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
)

//go:embed contract/CastleVaultUSD.bin
var castleVaultUSDBin string

const (
	usdID   = "usd"      // dollars on Ethereum
	usdCent = unit / 100 // a cent, in the 1e-8 units every amount is in

	usdStockLow  = 2_000_000 * unit  // the exchange makes itself more test dollars below this
	usdStockMint = 10_000_000 * unit // this many at a time
)

// usdNets are the networks that have dollars, and what the dollars there are
// called. Each network's are apart: they're in another contract.
var usdNets = []struct{ Net, ID string }{{"eth", usdID}, {"base", "usdbase"}, {solID, "usdsol"}}

// usdOn is the dollars on a network, "" if there are none.
func usdOn(net string) string {
	for _, n := range usdNets {
		if n.Net == net {
			return n.ID
		}
	}
	return ""
}

// isUSD: this coin is dollars, on any network.
func isUSD(id string) bool { return netOf(id) != id }

// netOf is the network a coin is on: for dollars the one their contract is
// on, for any other coin its own.
func netOf(id string) string {
	for _, n := range usdNets {
		if n.ID == id {
			return n.Net
		}
	}
	return id
}

// usdChain is what dollars look like in a list of coins: their network, with
// their own name.
func usdChain(id string) evmChain {
	c, _ := evmByID(netOf(id))
	name := "Dollars"
	if id != usdID {
		name += " on " + c.Name
	}
	c.ID, c.Name, c.Ticker, c.Price, c.Color, c.Badge = id, name, "USD", 1, "#2E7D4F", "$"
	return c
}

// payKey names a dollar vault that pays for an order: its number, with the
// network's dollars in front (not for Ethereum's, which came first).
func payKey(usd, vault string) string {
	if usd == usdID || vault == "" {
		return vault
	}
	return usd + ":" + vault
}

// payVault is payKey the other way.
func payVault(key string) (usd, vault string) {
	if usd, vault, ok := strings.Cut(key, ":"); ok {
		return usd, vault
	}
	return usdID, key
}

// evmContracts are the contracts on one EVM network ("" = none yet).
type evmContracts struct {
	Main string // CastleVault2
	PQ   string // CastleVaultPQ2 (vault_eth_quantum.go)
	USD  string // CastleVaultUSD, on the networks with dollars (usdNets)

	Old, OldPQ string // the versions before them (chain_evm_versions.go)
}

// usdLight is a light engine for the dollar contract on the same node as c,
// signing with the same keys.
func usdLight(c *EthEngine, contract string) *EthEngine {
	id := ""
	if c.chainID != nil {
		id = c.chainID.String()
	}
	ep := EthEndpoint{URL: c.url, Contract: contract, Client: c.client, ChainID: id,
		ExitDelay: c.cfg.ExitDelay, SignLocally: c.signLocal, Public: c.public}
	q := newEthLight(ep)
	if c.sol != nil {
		q = solLight(ep)
		q.sol.sim = c.sol.sim
	}
	q.signer, q.out, q.sender, q.shared, q.dollars = c.signer, c.out, c.sender, c.reads(), true
	return q
}

// vaultBin is the code this engine's vault contract must have.
func (e *EthEngine) vaultBin() string {
	if e.dollars {
		return castleVaultUSDBin
	}
	if e.bin != "" {
		return e.bin
	}
	return castleVaultBin
}

// tokenOf is where the dollar contract's token is: the first contract a
// contract makes has an address that follows from its own.
func tokenOf(contract string) string {
	return "0x" + fmt.Sprintf("%x", keccak([]byte{0xd6, 0x94}, wordAddr(contract)[12:], []byte{1})[12:])
}

// coinsOf is what an address has of the coin this engine is for: dollars, or
// the network's own coin (balanceOf always is that one: it pays the gas).
func (e *EthEngine) coinsOf(addr string) (*big.Int, error) {
	if !e.dollars {
		return e.balanceOf(addr)
	}
	if e.contract == "" {
		return big.NewInt(0), nil
	}
	if e.sol != nil {
		return e.solCoins(addr)
	}
	return e.askToken(calldata("balanceOf(address)", wordAddr(addr)))
}

func (e *EthEngine) coins(addr string) int64 {
	n, err := e.coinsOf(addr)
	if err != nil {
		return 0
	}
	return fromWei(n)
}

// freeDollars is free for dollars: what an address has, less what its own
// transactions that aren't in a block yet take (a payment, or a new vault).
func (e *EthEngine) freeDollars(addr string) (*big.Int, error) {
	if e.sol != nil {
		return e.solFreeCoins(addr)
	}
	waiting, err := e.waitingFrom(addr)
	if err != nil {
		return nil, err
	}
	left, err := e.coinsOf(addr)
	if err != nil {
		return nil, err
	}
	left = new(big.Int).Set(left)
	pay, open := selector("transfer(address,uint256)"), selector("open(address,uint64,uint256,uint256,(uint8,bytes32,bytes32))")
	for i, t := range waiting {
		if i > 0 && t.nonce == waiting[i-1].nonce {
			continue // (only one with each number can happen)
		}
		switch {
		case strings.EqualFold(t.to, tokenOf(e.contract)) && len(t.data) == 68 && bytes.Equal(t.data[:4], pay):
			left.Sub(left, new(big.Int).SetBytes(t.data[36:68]))
		case strings.EqualFold(t.to, e.contract) && len(t.data) > 100 && bytes.Equal(t.data[:4], open):
			left.Sub(left, new(big.Int).SetBytes(t.data[68:100]))
		}
	}
	if left.Sign() < 0 {
		left.SetInt64(0)
	}
	return left, nil
}

func (e *EthEngine) askToken(data string) (*big.Int, error) {
	b, err := e.ethCallTo(tokenOf(e.contract), data)
	if err != nil {
		return nil, err
	}
	if len(b) < 32 {
		return nil, errors.New("couldn't read the dollar token")
	}
	return new(big.Int).SetBytes(b[:32]), nil
}

var maxWord = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))

// openUSD is the call that opens a dollar vault with units of k's dollars (0
// is fine). The contract may take them because of the permit in it: a
// signature that only lets the vault contract take this much from k's address,
// and the contract only ever takes from who is calling it.
func (e *EthEngine) openUSD(k *btcec.PrivateKey, exch string, delay, units int64) (string, error) {
	sig := make([]byte, 65)
	if units > 0 {
		me := ethAddress(k)
		n, err := e.askToken(calldata("nonces(address)", wordAddr(me)))
		if err != nil {
			return "", err
		}
		sig = signDigest(k, permitDigest(e.chainID, tokenOf(e.contract), me, e.contract, toWei(units), n, maxWord))
	}
	return calldata("open(address,uint64,uint256,uint256,(uint8,bytes32,bytes32))",
		wordAddr(exch), wordU(delay), wordInt(toWei(units)), wordInt(maxWord), sigWords(sig)), nil
}

// permitDigest is what EIP-2612 has the owner of the dollars sign.
func permitDigest(chain *big.Int, token, owner, spender string, value, nonce, deadline *big.Int) []byte {
	domain := keccak(keccak([]byte("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)")),
		keccak([]byte("Castlekeep Test Dollar")), keccak([]byte("1")), wordInt(chain), wordAddr(token))
	what := keccak(keccak([]byte("Permit(address owner,address spender,uint256 value,uint256 nonce,uint256 deadline)")),
		wordAddr(owner), wordAddr(spender), wordInt(value), wordInt(nonce), wordInt(deadline))
	return keccak([]byte{0x19, 0x01}, domain, what)
}

// deployUSD puts CastleVaultUSD on a local test node from its faucet
// account, unless a kept one is still there. (Called from Start.)
func (e *EthEngine) deployUSD() error {
	if a := e.cfg.USDContract; a != "" && e.codeIs(a, castleVaultUSDBin) {
		e.usdContract = a
		return nil
	}
	hash, err := e.callStr("eth_sendTransaction", map[string]string{
		"from": e.faucetAddr, "data": "0x" + strings.TrimSpace(castleVaultUSDBin), "gas": "0x3d0900"})
	if err != nil {
		return fmt.Errorf("couldn't deploy the dollar contract: %v", err)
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
		return errors.New("deploying the dollar contract failed")
	}
	e.usdContract = rc.ContractAddress
	return nil
}

// ------------------------------------------------------------------ the exchange

// attachUSD gives the exchange dollars on a network, if it has the contract
// or can put it there (x.mu held).
func (x *Exchange) attachUSD(eth *xEth, ep EthEndpoint) {
	id := usdOn(eth.id)
	if id == "" || !ep.Public && ep.USDContract == "" {
		return
	}
	xe := &xEth{id: id, ticker: usdChain(id).Ticker, c: usdLight(eth.c, ep.USDContract), delay: ep.ExitDelay, price: dollars(1), mode: "honest",
		vaults: map[string]*xEthVault{}}
	xe.q = pqLight(xe.c)
	x.evm[id] = xe
	x.usdKeys()
}

// usdKeys: dollars use their network's key and address (also after loading a file).
func (x *Exchange) usdKeys() {
	for _, n := range usdNets {
		xe, net := x.evm[n.ID], x.evm[n.Net]
		if xe == nil || net == nil {
			continue
		}
		xe.key, xe.addr, xe.price = net.key, net.addr, dollars(1)
		xe.c.sendsAs(net.addr)
		xe.q.sendsAs(net.addr)
	}
}

// usdStock keeps the exchange supplied: the vault contract may take its
// dollars, and it has enough of them. On a private chain only once a wallet
// asks about dollars, so it sends nothing for nothing. (x.mu held.)
func (x *Exchange) usdStock(xe *xEth) {
	if xe.c.contract == "" || !xe.c.public && !xe.wanted && len(xe.vaults) == 0 || time.Since(xe.lastTry) < setupEvery {
		return
	}
	xe.lastTry = time.Now()
	if xe.deployTx != "" { // the last thing it sent
		if xe.c.receipt(xe.deployTx) == 0 {
			if !xe.c.lost(xe.deployTx) {
				return
			}
		}
		xe.deployTx = ""
	}
	if xe.c.sol != nil {
		x.solStock(xe)
		return
	}
	may, err := xe.c.askToken(calldata("allowance(address,address)", wordAddr(xe.addr), wordAddr(xe.c.contract)))
	if err != nil {
		return
	}
	has, err := xe.c.coinsOf(xe.addr)
	if err != nil {
		return
	}
	xe.stocked, xe.setupNote = may.BitLen() >= 200 && has.Sign() > 0, ""
	send := func(what, data string) {
		hash, err := xe.c.sendRaw(map[string]string{"from": xe.addr, "to": tokenOf(xe.c.contract), "data": data},
			&TxInfo{Label: what}, "sent", "refused")
		if err != nil {
			xe.setupNote, xe.lastTry = "Couldn't get its test dollars yet: "+revertReason(err), time.Now().Add(5*setupEvery)
			return
		}
		xe.deployTx, xe.setupNote = hash, what+" (transaction "+hash+")."
	}
	if may.BitLen() < 200 {
		send("Letting the vault contract take the exchange's test dollars", calldata("approve(address,uint256)", wordAddr(xe.c.contract), wordInt(maxWord)))
	}
	if fromWei(has) < usdStockLow && time.Since(xe.lastTry) >= 0 {
		send("Making test dollars", calldata("mint(address,uint256)", wordAddr(xe.addr), wordInt(toWei(usdStockMint))))
	}
}

// ------------------------------------------------------------------ the wallet

// attachUSD gives the wallet dollars on a network, with its key and address
// there (w.mu held).
func (w *Wallet) attachUSD(eth *wEth, ep EthEndpoint) {
	id := usdOn(eth.id)
	if id == "" || !ep.Public && ep.USDContract == "" {
		return
	}
	we := &wEth{evmPurse: &evmPurse{id: id, ticker: usdChain(id).Ticker, c: usdLight(eth.c, ep.USDContract), delay: ep.ExitDelay}}
	we.q = pqLight(we.c)
	w.evm[id] = we
	w.usdKeys()
}

func (w *Wallet) usdKeys() {
	for _, n := range usdNets {
		we, net := w.evm[n.ID], w.evm[n.Net]
		if we == nil || net == nil {
			continue
		}
		we.key, we.addr = net.key, net.addr
		we.c.sendsAs(net.addr)
		we.q.sendsAs(net.addr)
	}
}

// hasUSD: this wallet and its exchange have dollars on some network (w.mu held).
func (w *Wallet) hasUSD() bool {
	for _, n := range usdNets {
		if w.evm[n.ID] != nil {
			return true
		}
	}
	return false
}

// usdSetup finds and checks the dollar contract on a public network (w.mu held).
func (w *Wallet) usdSetup(we *wEth) {
	if !we.c.public || we.checked || time.Since(we.lastLook) < lookEvery {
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
	addr := we.c.contract
	if net := w.evm[netOf(we.id)]; addr == "" && net != nil && net.lookup != nil {
		addr = net.lookup().USD
	}
	if addr == "" {
		we.setupNote = "The exchange hasn't put the dollar " + contractWord(we.id) + " on the network yet. It does that by itself."
		return
	}
	if !we.c.codeOK(addr) {
		we.c.contract = ""
		we.setupNote = "The " + contractWord(we.id) + " at " + addr + " isn't this version's CastleVaultUSD code, so your wallet won't use it."
		return
	}
	we.c.contract, we.checked, we.setupNote = addr, true, ""
}

// ------------------------------------------------------------------ the watchtower

// attachUSD lets the watchtower submit the states of dollar vaults too, with
// the same fee key (t.mu held).
func (t *Tower) attachUSD(eth *towerEVM, ep EthEndpoint) {
	id := usdOn(eth.id)
	if id == "" || !ep.Public && ep.USDContract == "" {
		return
	}
	t.evm[id] = &towerEVM{id: id, ticker: eth.ticker, c: usdLight(eth.c, ep.USDContract), public: ep.Public}
}
