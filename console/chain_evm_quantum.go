package main

// Calls to CastleVaultPQ2 (contract/CastleVaultPQ2.sol), the quantum-resistant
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
	"strconv"
	"strings"
)

//go:embed contract/CastleVaultPQ2.bin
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
	withOlder(q, c.oldPQ, castleVaultPQOldBin) // chain_evm_versions.go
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
	if e.sol != nil {
		ok, _ := e.solCode(addr)
		return ok
	}
	code, err := e.callStr("eth_getCode", addr, "latest")
	want := chainCode(bin)
	return err == nil && want != "" && strings.ToLower(strings.TrimPrefix(code, "0x")) == want
}

// codeSize finds how long the code that stays is, and where it starts, in the
// piece that returns it: 61 <size> 80 61 <from> 5f 39 5f f3 fe.
func codeSize(bin string) (size, from string) {
	const end = "5f395ff3fe"
	for i := 0; i+24 <= len(bin); i++ {
		if s := bin[i : i+24]; s[:2] == "61" && s[6:10] == "8061" && s[14:] == end && only(s[2:6]+s[10:14], isHexed) {
			return s[2:6], s[10:14]
		}
	}
	return "", ""
}

// chainCode is what a contract's compiled code (hex) leaves on the chain. The
// first part only runs once, and ends by saying how long the rest is and where
// it starts. All of it must match: with a piece missing, a contract could take
// coins and then fail to pay them out.
func chainCode(bin string) string {
	bin = strings.ToLower(strings.TrimSpace(bin))
	s, f := codeSize(bin)
	if s == "" {
		return ""
	}
	size, _ := strconv.ParseInt(s, 16, 32)
	from, _ := strconv.ParseInt(f, 16, 32)
	if 2*(from+size) > int64(len(bin)) {
		return ""
	}
	return bin[2*from : 2*(from+size)]
}

func (e *EthEngine) pqCodeOK(addr string) bool { return e.codeIs(addr, castleVaultPQBin) }

// deployLocal puts a contract on a local test node from its faucet account,
// and answers its address.
func (e *EthEngine) deployLocal(bin, gas, what string) (string, error) {
	hash, err := e.callStr("eth_sendTransaction", map[string]string{
		"from": e.faucetAddr, "data": "0x" + strings.TrimSpace(bin), "gas": gas})
	if err != nil {
		return "", fmt.Errorf("couldn't deploy %s: %v", what, err)
	}
	if _, err := e.call("evm_mine"); err != nil {
		return "", err
	}
	rr, err := e.call("eth_getTransactionReceipt", hash)
	if err != nil {
		return "", err
	}
	var rc struct {
		ContractAddress string `json:"contractAddress"`
		Status          string `json:"status"`
	}
	json.Unmarshal(rr, &rc)
	if rc.Status != "0x1" || rc.ContractAddress == "" {
		return "", fmt.Errorf("deploying %s failed", what)
	}
	return rc.ContractAddress, nil
}

// deployPQ puts CastleVaultPQ on a local test node from its faucet account,
// unless a kept one (cfg.PQContract) is still there. (Called from Start.)
func (e *EthEngine) deployPQ() error {
	if e.cfg.PQContract != "" && e.pqCodeOK(e.cfg.PQContract) {
		e.pqContract = e.cfg.PQContract
		return nil
	}
	var err error
	e.pqContract, err = e.deployLocal(castleVaultPQBin, "0x2dc6c0", "the quantum-resistant contract")
	return err
}
