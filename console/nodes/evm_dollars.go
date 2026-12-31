package nodes

// Dollars in a vault (separate programs + browser wallet): the contract side.
// contract/CastleVaultUSD.sol has CastleVault's rules, states and messages,
// but holds a test dollar token instead of ETH. The vault contract makes the
// token itself, so one address says where both are. (Solana has a program
// that does the same: nodes/sol_dollars.go.)
//
// To the rest of the programs dollars are one more coin on each network that
// has them, worth $1: "usd" on Ethereum, "usdbase" on Base (USDNets). Both
// programs keep it in their EVM coins next to the network's own, with the same
// key, address, node and waiting transactions, but its own contract. It isn't
// one of EVMChains, since it has no chain of its own (the Sepolia test
// networks on a server). wallet/dollars.go has the rest.
//
// The token is made up and anyone can make more: it's worth nothing.
//
// Test networks only. Not audited.

import (
	"bytes"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/contract"

	"github.com/btcsuite/btcd/btcec/v2"
)

var CastleVaultUSDBin = contract.VaultUSD

// USDOn is the dollars on a network, "" if there are none.
func USDOn(net string) string {
	for _, n := range basics.USDNets {
		if n.Net == net {
			return n.ID
		}
	}
	return ""
}

// USDChain is what dollars look like in a list of coins: their network, with
// their own name.
func USDChain(id string) evmChain {
	c, _ := EVMByID(basics.NetOf(id))
	name := "Dollars"
	if id != basics.USDID {
		name += " on " + c.Name
	}
	c.ID, c.Name, c.Ticker, c.Price, c.Color, c.Badge = id, name, "USD", 1, "#2E7D4F", "$"
	return c
}

// PayKey names a dollar vault that pays for an order: its number, with the
// network's dollars in front (not for Ethereum's, which came first).
func PayKey(usd, vault string) string {
	if usd == basics.USDID || vault == "" {
		return vault
	}
	return usd + ":" + vault
}

// PayVault is PayKey the other way.
func PayVault(key string) (usd, vault string) {
	if usd, vault, ok := strings.Cut(key, ":"); ok {
		return usd, vault
	}
	return basics.USDID, key
}

// EVMContracts are the contracts on one EVM network ("" = none yet).
type EVMContracts struct {
	Main string // CastleVault2
	PQ   string // CastleVaultPQ2 (wallet/eth_quantum.go)
	USD  string // CastleVaultUSD, on the networks with dollars (USDNets)

	Old, OldPQ string // the versions before them (nodes/evm_versions.go)
}

// USDLight is a light engine for the dollar contract on the same node as c,
// signing with the same keys.
func USDLight(c *EthEngine, contract string) *EthEngine {
	id := ""
	if c.ChainID != nil {
		id = c.ChainID.String()
	}
	ep := EthEndpoint{URL: c.URL, Contract: contract, Client: c.Client, ChainID: id,
		ExitDelay: c.Cfg.ExitDelay, SignLocally: c.SignLocal, Public: c.Public}
	q := NewEthLight(ep)
	if c.Sol != nil {
		q = SolLight(ep)
		q.Sol.Sim = c.Sol.Sim
	}
	q.Signer, q.Out, q.Sender, q.shared, q.Dollars = c.Signer, c.Out, c.Sender, c.Reads(), true
	return q
}

// VaultBin is the code this engine's vault contract must have.
func (e *EthEngine) VaultBin() string {
	if e.Dollars {
		return CastleVaultUSDBin
	}
	if e.bin != "" {
		return e.bin
	}
	return CastleVaultBin
}

// TokenOf is where the dollar contract's token is: the first contract a
// contract makes has an address that follows from its own.
func TokenOf(contract string) string {
	return "0x" + fmt.Sprintf("%x", Keccak([]byte{0xd6, 0x94}, WordAddr(contract)[12:], []byte{1})[12:])
}

// CoinsOf is what an address has of the coin this engine is for: dollars, or
// the network's own coin (balanceOf always is that one: it pays the gas).
func (e *EthEngine) CoinsOf(addr string) (*big.Int, error) {
	if !e.Dollars {
		return e.BalanceOf(addr)
	}
	if e.Contract == "" {
		return big.NewInt(0), nil
	}
	if e.Sol != nil {
		return e.solCoins(addr)
	}
	return e.AskToken(Calldata("balanceOf(address)", WordAddr(addr)))
}

func (e *EthEngine) Coins(addr string) int64 {
	n, err := e.CoinsOf(addr)
	if err != nil {
		return 0
	}
	return FromWei(n)
}

// FreeDollars is free for dollars: what an address has, less what its own
// transactions that aren't in a block yet take (a payment, or a new vault).
func (e *EthEngine) FreeDollars(addr string) (*big.Int, error) {
	if e.Sol != nil {
		return e.solFreeCoins(addr)
	}
	waiting, err := e.waitingFrom(addr)
	if err != nil {
		return nil, err
	}
	left, err := e.CoinsOf(addr)
	if err != nil {
		return nil, err
	}
	left = new(big.Int).Set(left)
	pay, open := Selector("transfer(address,uint256)"), Selector("open(address,uint64,uint256,uint256,(uint8,bytes32,bytes32))")
	for i, t := range waiting {
		if i > 0 && t.nonce == waiting[i-1].nonce {
			continue // (only one with each number can happen)
		}
		switch {
		case strings.EqualFold(t.to, TokenOf(e.Contract)) && len(t.data) == 68 && bytes.Equal(t.data[:4], pay):
			left.Sub(left, new(big.Int).SetBytes(t.data[36:68]))
		case strings.EqualFold(t.to, e.Contract) && len(t.data) > 100 && bytes.Equal(t.data[:4], open):
			left.Sub(left, new(big.Int).SetBytes(t.data[68:100]))
		}
	}
	if left.Sign() < 0 {
		left.SetInt64(0)
	}
	return left, nil
}

func (e *EthEngine) AskToken(data string) (*big.Int, error) {
	b, err := e.EthCallTo(TokenOf(e.Contract), data)
	if err != nil {
		return nil, err
	}
	if len(b) < 32 {
		return nil, errors.New("couldn't read the dollar token")
	}
	return new(big.Int).SetBytes(b[:32]), nil
}

var MaxWord = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))

// OpenUSD is the call that opens a dollar vault with units of k's dollars (0
// is fine). The contract may take them because of the permit in it: a
// signature that only lets the vault contract take this much from k's address,
// and the contract only ever takes from who is calling it.
func (e *EthEngine) OpenUSD(k *btcec.PrivateKey, exch string, delay, units int64) (string, error) {
	sig := make([]byte, 65)
	if units > 0 {
		me := EthAddress(k)
		n, err := e.AskToken(Calldata("nonces(address)", WordAddr(me)))
		if err != nil {
			return "", err
		}
		sig = SignDigest(k, permitDigest(e.ChainID, TokenOf(e.Contract), me, e.Contract, ToWei(units), n, MaxWord))
	}
	return Calldata("open(address,uint64,uint256,uint256,(uint8,bytes32,bytes32))",
		WordAddr(exch), WordU(delay), WordInt(ToWei(units)), WordInt(MaxWord), SigWords(sig)), nil
}

// permitDigest is what EIP-2612 has the owner of the dollars sign.
func permitDigest(chain *big.Int, token, owner, spender string, value, nonce, deadline *big.Int) []byte {
	domain := Keccak(Keccak([]byte("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)")),
		Keccak([]byte("Castlekeep Test Dollar")), Keccak([]byte("1")), WordInt(chain), WordAddr(token))
	what := Keccak(Keccak([]byte("Permit(address owner,address spender,uint256 value,uint256 nonce,uint256 deadline)")),
		WordAddr(owner), WordAddr(spender), WordInt(value), WordInt(nonce), WordInt(deadline))
	return Keccak([]byte{0x19, 0x01}, domain, what)
}

// deployUSD puts CastleVaultUSD on a local test node from its faucet
// account, unless a kept one is still there. (Called from Start.)
func (e *EthEngine) deployUSD() error {
	if a := e.Cfg.USDContract; a != "" && e.CodeIs(a, CastleVaultUSDBin) {
		e.USDContract = a
		return nil
	}
	var err error
	e.USDContract, err = e.deployLocal(CastleVaultUSDBin, "0x3d0900", "the dollar contract")
	return err
}
