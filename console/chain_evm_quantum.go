package main

// Calls to CastleVaultPQ (contract/CastleVaultPQ.sol), the quantum-resistant
// vault on the EVM chains. It has CastleVault's calls, but every signature
// that moves the vault is a one-time hash-based signature (vault_eth_quantum_keys.go), and
// requesting an exit needs one too. It sits next to CastleVault: vaults on
// the old contract keep working as before.
//
// Test networks only. Not audited.

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

//go:embed contract/CastleVaultPQ.bin
var castleVaultPQBin string

// abiBytes is a `bytes` argument (encoded after the fixed-size ones).
type abiBytes []byte

// calldataArgs is calldata with `bytes` arguments; other arguments are
// 32-byte words.
func calldataArgs(sig string, args ...any) string {
	var head, tail []byte
	n := 32 * len(args)
	for _, a := range args {
		switch a := a.(type) {
		case abiBytes:
			head = append(head, wordU(int64(n+len(tail)))...)
			tail = append(tail, wordU(int64(len(a)))...)
			tail = append(tail, a...)
			if r := len(a) % 32; r != 0 {
				tail = append(tail, make([]byte, 32-r)...)
			}
		case []byte:
			head = append(head, a...)
		default:
			panic(fmt.Sprintf("calldataArgs: %T", a))
		}
	}
	return calldata(sig, append(head, tail...))
}

func wordBool(b bool) []byte {
	if b {
		return wordU(1)
	}
	return wordU(0)
}

// pqLight is a light engine for the CastleVaultPQ contract on the same node
// as c, signing with the same keys.
func pqLight(c *EthEngine) *EthEngine {
	id := ""
	if c.chainID != nil {
		id = c.chainID.String()
	}
	q := newEthLight(EthEndpoint{URL: c.url, Contract: c.pqContract, Client: c.client, ChainID: id,
		ExitDelay: c.cfg.ExitDelay, SignLocally: c.signLocal, Public: c.public})
	q.signer, q.out, q.sender, q.shared = c.signer, c.out, c.sender, c.reads()
	return q
}

// exitMessage is the contract's exitHash(id).
func (e *EthEngine) exitMessage(id *big.Int) []byte {
	ca := wordAddr(e.contract)[12:]
	return keccak([]byte("castlekeep-exit"), wordInt(e.chainID), ca, wordInt(id))
}

func pqOpenCall(exch string, delay int64, userKey, exchKey []byte) string {
	return calldata("open(address,uint64,bytes32,bytes32)", wordAddr(exch), wordU(delay), word(userKey), word(exchKey))
}

func pqSettleCall(id *big.Int, nonce, userUnits int64, us, es []byte) string {
	return calldataArgs("settle(uint256,uint64,uint256,bytes,bytes)", wordInt(id), wordU(nonce), wordInt(toWei(userUnits)), abiBytes(us), abiBytes(es))
}

func pqSubmitCall(id *big.Int, nonce, userUnits int64, us, es []byte) string {
	return calldataArgs("submitState(uint256,uint64,uint256,bytes,bytes)", wordInt(id), wordU(nonce), wordInt(toWei(userUnits)), abiBytes(us), abiBytes(es))
}

func pqExitCall(id *big.Int, byExchange bool, sig []byte) string {
	return calldataArgs("requestExit(uint256,bool,bytes)", wordInt(id), wordBool(byExchange), abiBytes(sig))
}

// readKeys reads the two books' keys a vault was opened with.
func (e *EthEngine) readKeys(id *big.Int) (user, exch []byte, err error) {
	b, err := e.ethCall(calldata("keys(uint256)", wordInt(id)))
	if err != nil || len(b) < 64 {
		return nil, nil, errors.New("couldn't read the vault's keys")
	}
	return b[0:32], b[32:64], nil
}

// verifyOnChain asks the contract whether sig on msg checks out against key.
func (e *EthEngine) verifyOnChain(key, msg, sig []byte) (bool, error) {
	b, err := e.ethCall(calldataArgs("verify(bytes32,bytes32,bytes)", word(key), word(msg), abiBytes(sig)))
	if err != nil || len(b) < 32 {
		return false, err
	}
	return b[31] == 1, nil
}

// codeIs reports whether addr holds exactly the code a deployment of bin
// leaves on the chain (that code is part of the compiled .bin).
func (e *EthEngine) codeIs(addr, bin string) bool {
	code, err := e.callStr("eth_getCode", addr, "latest")
	code = strings.ToLower(strings.TrimPrefix(code, "0x"))
	if err != nil || len(code) < 200 {
		return false
	}
	return strings.Contains(strings.ToLower(strings.TrimSpace(bin)), code)
}

func (e *EthEngine) pqCodeOK(addr string) bool { return e.codeIs(addr, castleVaultPQBin) }

// deployPQ puts CastleVaultPQ on a local test node from its faucet account,
// unless a kept one (cfg.PQContract) is still there. (Called from Start.)
func (e *EthEngine) deployPQ() error {
	if e.cfg.PQContract != "" && e.pqCodeOK(e.cfg.PQContract) {
		e.pqContract = e.cfg.PQContract
		return nil
	}
	hash, err := e.callStr("eth_sendTransaction", map[string]string{
		"from": e.faucetAddr, "data": "0x" + strings.TrimSpace(castleVaultPQBin), "gas": "0x2dc6c0"})
	if err != nil {
		return fmt.Errorf("couldn't deploy the quantum-resistant contract: %v", err)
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
		return errors.New("deploying the quantum-resistant contract failed")
	}
	e.pqContract = rc.ContractAddress
	return nil
}
