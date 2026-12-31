package nodes

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/store"

	"github.com/btcsuite/btcd/wire"
)

func TxRec(tx *wire.MsgTx) string {
	if tx == nil {
		return ""
	}
	return TxHex(tx)
}

func TxLoad(s string) (*wire.MsgTx, error) {
	if s == "" {
		return nil, nil
	}
	return ParseTxHex(s)
}

type UTXORec struct {
	Op     wire.OutPoint
	Amt    int64
	Script []byte `json:",omitempty"` // the wallet address it pays (none: the wallet's first, Taproot, address)
}

func UTXORecs(us []UTXO) []UTXORec {
	out := []UTXORec{}
	for _, u := range us {
		out = append(out, UTXORec{u.Op, u.Amt, u.Script})
	}
	return out
}

func UTXOLoad(rs []UTXORec) []UTXO {
	var out []UTXO
	for _, r := range rs {
		out = append(out, UTXO{r.Op, r.Amt, r.Script})
	}
	return out
}

// NotRunning says which saved chains aren't running this time. Their saved
// data stays in the file unchanged (see kept), ready for when they run again.
func NotRunning[U, E any](path string, utxo map[string]U, evm map[string]E) {
	var names []string
	for id := range utxo {
		names = append(names, strings.ToUpper(id))
	}
	for id := range evm {
		names = append(names, EVMName(id))
	}
	if len(names) == 0 {
		return
	}
	sort.Strings(names)
	fmt.Printf("Not running this time: %s. Their saved keys, coins and vaults stay in %s for when they run again.\n",
		strings.Join(names, ", "), filepath.Base(path))
}

// SameChain refuses a saved file made on a different test chain (for example
// after the chains program was started with -fresh).
func SameChain(path, chain, saved string, c *ChainConn) error {
	now := c.Tag()
	switch {
	case saved == "" || now == "" || saved == now:
		return nil
	case saved == SignetBlock1:
		return fmt.Errorf("%s was made on Bitcoin's signet (the public test networks), and the chains running now are the private test chains. "+
			"Start the chains with -network testnets to use it, or start this program with another -data folder", path)
	case now == SignetBlock1:
		return fmt.Errorf("%s was made on the private test chains, and the chains running now are the public test networks. "+
			"Start the chains without -network to use it, or start this program with another -data folder", path)
	}
	return fmt.Errorf("%s was saved on a different %s test chain (the chains were started fresh). "+
		"Start this program with -fresh as well, or start the chains without -fresh", path, strings.ToUpper(chain))
}

// SignetBlock1 is the hash of block 1 on Bitcoin's signet: the Bitcoin tag
// (ChainConn.tag) of a file made on the public test networks.
const SignetBlock1 = "00000086d6b2636cb2a392d45edc4ec544a10024d30141c9adf4bfd9de533b53"

// The chains program remembers the CastleVault contract it deployed, with a
// hash of the compiled code, and only reuses it for the same code.
type ContractRec struct {
	Contract, Code string
	PQ, PQCode     string `json:",omitempty"` // CastleVaultPQ (nodes/evm_quantum.go)
	USD, USDCode   string `json:",omitempty"` // CastleVaultUSD (nodes/evm_dollars.go)
	Old, OldPQ     string `json:",omitempty"` // the versions before the first two (nodes/evm_versions.go)
}

func codeHash() string { return BinHash(CastleVaultBin) }

func BinHash(bin string) string {
	return hex.EncodeToString(basics.Hash32([]byte(strings.TrimSpace(bin))))[:16]
}

func readContractRec(path string) ContractRec {
	var r ContractRec
	if data, err := os.ReadFile(path); err == nil {
		json.Unmarshal(data, &r)
	}
	return r
}

func KeptContract(path string) string {
	if r := readContractRec(path); r.Code == codeHash() {
		return r.Contract
	}
	return ""
}

func KeptPQContract(path string) string {
	if r := readContractRec(path); r.PQCode == BinHash(CastleVaultPQBin) {
		return r.PQ
	}
	return ""
}

func KeptUSDContract(path string) string {
	if r := readContractRec(path); r.USDCode == BinHash(CastleVaultUSDBin) {
		return r.USD
	}
	return ""
}

// SaveContract remembers the contracts' addresses (all but the first may be "").
func SaveContract(path string, at EVMContracts) error {
	r := ContractRec{Contract: at.Main, Code: codeHash(), Old: at.Old, OldPQ: at.OldPQ}
	if at.PQ != "" {
		r.PQ, r.PQCode = at.PQ, BinHash(CastleVaultPQBin)
	}
	if at.USD != "" {
		r.USD, r.USDCode = at.USD, BinHash(CastleVaultUSDBin)
	}
	b, _ := json.MarshalIndent(r, "", " ")
	return store.WriteFile(path, b)
}
