package nodes

// Calls to CastleVaultPQ2 (contract/CastleVaultPQ2.sol), the quantum-resistant
// vault on the EVM chains. It has CastleVault's calls, but every signature
// that moves the vault is a one-time hash-based signature (rules/quantum_keys.go), and
// requesting an exit needs one too. It sits next to CastleVault: vaults on
// the old contract keep working as before.
//
// Test networks only. Not audited.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/contract"
)

var CastleVaultPQBin = contract.VaultPQ

// AbiBytes is a `bytes` argument (encoded after the fixed-size ones).
type AbiBytes []byte

// CalldataArgs is calldata with `bytes` arguments; other arguments are
// 32-byte words.
func CalldataArgs(sig string, args ...any) string {
	var head, tail []byte
	n := 32 * len(args)
	for _, a := range args {
		switch a := a.(type) {
		case AbiBytes:
			head = append(head, WordU(int64(n+len(tail)))...)
			tail = append(tail, WordU(int64(len(a)))...)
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
	return Calldata(sig, append(head, tail...))
}

func wordBool(b bool) []byte {
	if b {
		return WordU(1)
	}
	return WordU(0)
}

// PQLight is a light engine for the CastleVaultPQ contract on the same node
// as c, signing with the same keys.
func PQLight(c *EthEngine) *EthEngine {
	id := ""
	if c.ChainID != nil {
		id = c.ChainID.String()
	}
	q := NewEthLight(EthEndpoint{URL: c.URL, Contract: c.PQContract, Client: c.Client, ChainID: id,
		ExitDelay: c.Cfg.ExitDelay, SignLocally: c.SignLocal, Public: c.Public})
	q.Signer, q.Out, q.Sender, q.shared = c.Signer, c.Out, c.Sender, c.Reads()
	WithOlder(q, c.oldPQ, CastleVaultPQOldBin) // nodes/evm_versions.go
	return q
}

// ExitMessage is the contract's exitHash(id).
func (e *EthEngine) ExitMessage(id *big.Int) []byte {
	ca := WordAddr(e.Contract)[12:]
	return Keccak([]byte("castlekeep-exit"), WordInt(e.ChainID), ca, WordInt(id))
}

func PQOpenCall(exch string, delay int64, userKey, exchKey []byte) string {
	return Calldata("open(address,uint64,bytes32,bytes32)", WordAddr(exch), WordU(delay), Word(userKey), Word(exchKey))
}

func PQSettleCall(id *big.Int, nonce, userUnits int64, us, es []byte) string {
	return CalldataArgs("settle(uint256,uint64,uint256,bytes,bytes)", WordInt(id), WordU(nonce), WordInt(ToWei(userUnits)), AbiBytes(us), AbiBytes(es))
}

func PQSubmitCall(id *big.Int, nonce, userUnits int64, us, es []byte) string {
	return CalldataArgs("submitState(uint256,uint64,uint256,bytes,bytes)", WordInt(id), WordU(nonce), WordInt(ToWei(userUnits)), AbiBytes(us), AbiBytes(es))
}

func PQExitCall(id *big.Int, byExchange bool, sig []byte) string {
	return CalldataArgs("requestExit(uint256,bool,bytes)", WordInt(id), wordBool(byExchange), AbiBytes(sig))
}

// ReadKeys reads the two books' keys a vault was opened with.
func (e *EthEngine) ReadKeys(id *big.Int) (user, exch []byte, err error) {
	b, err := e.EthCall(Calldata("keys(uint256)", WordInt(id)))
	if err != nil || len(b) < 64 {
		return nil, nil, errors.New("couldn't read the vault's keys")
	}
	return b[0:32], b[32:64], nil
}

// VerifyOnChain asks the contract whether sig on msg checks out against key.
func (e *EthEngine) VerifyOnChain(key, msg, sig []byte) (bool, error) {
	b, err := e.EthCall(CalldataArgs("verify(bytes32,bytes32,bytes)", Word(key), Word(msg), AbiBytes(sig)))
	if err != nil || len(b) < 32 {
		return false, err
	}
	return b[31] == 1, nil
}

// CodeIs reports whether addr holds exactly the code a deployment of bin
// leaves on the chain (that code is part of the compiled .bin).
func (e *EthEngine) CodeIs(addr, bin string) bool {
	if e.Sol != nil {
		ok, _ := e.solCode(addr)
		return ok
	}
	code, err := e.CallStr("eth_getCode", addr, "latest")
	want := ChainCode(bin)
	return err == nil && want != "" && strings.ToLower(strings.TrimPrefix(code, "0x")) == want
}

// CodeSize finds how long the code that stays is, and where it starts, in the
// piece that returns it: 61 <size> 80 61 <from> 5f 39 5f f3 fe.
func CodeSize(bin string) (size, from string) {
	const end = "5f395ff3fe"
	for i := 0; i+24 <= len(bin); i++ {
		if s := bin[i : i+24]; s[:2] == "61" && s[6:10] == "8061" && s[14:] == end && basics.Only(s[2:6]+s[10:14], basics.IsHexed) {
			return s[2:6], s[10:14]
		}
	}
	return "", ""
}

// ChainCode is what a contract's compiled code (hex) leaves on the chain. The
// first part only runs once, and ends by saying how long the rest is and where
// it starts. All of it must match: with a piece missing, a contract could take
// coins and then fail to pay them out.
func ChainCode(bin string) string {
	bin = strings.ToLower(strings.TrimSpace(bin))
	s, f := CodeSize(bin)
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

func (e *EthEngine) PQCodeOK(addr string) bool { return e.CodeIs(addr, CastleVaultPQBin) }

// deployLocal puts a contract on a local test node from its faucet account,
// and answers its address.
func (e *EthEngine) deployLocal(bin, gas, what string) (string, error) {
	hash, err := e.CallStr("eth_sendTransaction", map[string]string{
		"from": e.FaucetAddr, "data": "0x" + strings.TrimSpace(bin), "gas": gas})
	if err != nil {
		return "", fmt.Errorf("couldn't deploy %s: %v", what, err)
	}
	if _, err := e.Call("evm_mine"); err != nil {
		return "", err
	}
	rr, err := e.Call("eth_getTransactionReceipt", hash)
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
	if e.Cfg.PQContract != "" && e.PQCodeOK(e.Cfg.PQContract) {
		e.PQContract = e.Cfg.PQContract
		return nil
	}
	var err error
	e.PQContract, err = e.deployLocal(CastleVaultPQBin, "0x2dc6c0", "the quantum-resistant contract")
	return err
}
