package nodes

// Two versions of the vault contracts.
//
// CastleVault2 and CastleVaultPQ2 (25 December 2026) replaced CastleVault and
// CastleVaultPQ. In the first ones, closing a vault pays both sides in one go,
// and an address that refuses its coins stops the other side's payment too. An
// ordinary address can be given code that does that, so an exchange could have
// kept a user's coins locked up. In the new ones each side is paid by itself.
// (CastleVaultUSD and the program on Solana never had this.)
//
// New vaults are opened on the new contracts. Vaults on the old ones stay
// there and work as before, until they're closed. Vault numbers on the new
// contracts start at FirstVault, so a vault's number says where it is: at(id)
// is the engine for its contract.
//
// Test networks only. Not audited.

import (
	"math/big"
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/contract"
)

var CastleVaultOldBin = contract.VaultOld

var CastleVaultPQOldBin = contract.VaultPQOld

// FirstVault is the first vault's number on the new contracts. (The old ones
// would need a million vaults to get there.)
const FirstVault = 1_000_000

func OnOldContract(id *big.Int) bool { return id != nil && id.Cmp(big.NewInt(FirstVault)) < 0 }

// At is the engine for the contract that vault id is on: this one, or the
// version before it.
func (e *EthEngine) At(id *big.Int) *EthEngine {
	if e.Older != nil && OnOldContract(id) {
		return e.Older
	}
	return e
}

// WithOlder adds the engine for the contract before c's, at addr ("": there is
// none that we know of). Same node, same keys.
func WithOlder(c *EthEngine, addr, bin string) {
	if c.Sol != nil || c.Dollars {
		return
	}
	id := ""
	if c.ChainID != nil {
		id = c.ChainID.String()
	}
	o := NewEthLight(EthEndpoint{URL: c.URL, Contract: addr, Client: c.Client, ChainID: id,
		ExitDelay: c.Cfg.ExitDelay, SignLocally: c.SignLocal, Public: c.Public})
	o.Signer, o.Out, o.Sender, o.shared, o.bin = c.Signer, c.Out, c.Sender, c.Reads(), bin
	c.Older = o
}

// SendsAs: this engine's transactions come from addr (and its older one's).
func (e *EthEngine) SendsAs(addr string) {
	e.Sender = addr
	if e.Older != nil {
		e.Older.Sender = addr
	}
}

// savedOn says which contracts a saved file's vaults are on. Files from before
// the new contracts (no Ver) have the old ones' addresses in the usual place.
type savedOn struct{ main, pq, oldMain, oldPQ string }

// ContractsVer marks files that know both versions.
const ContractsVer = 2

func SavedContracts(chain string, ver int, main, pq, oldMain, oldPQ string) savedOn {
	if ver < ContractsVer && !basics.IsUSD(chain) && !IsSol(chain) {
		return savedOn{oldMain: main, oldPQ: pq}
	}
	return savedOn{main, pq, oldMain, oldPQ}
}

// Use fills in contracts the chains program doesn't know (any more) from the
// file, on a public network. (On a private one that means a new chain.)
func (s savedOn) Use(c, q *EthEngine) {
	if !c.Public {
		return
	}
	if c.Contract == "" && s.main != "" && c.CodeOK(s.main) {
		c.Contract = s.main
	}
	if q.Contract == "" && s.pq != "" && q.PQCodeOK(s.pq) {
		q.Contract = s.pq
	}
	if c.Older != nil && c.Older.Contract == "" {
		c.Older.Contract = s.oldMain
	}
	if q.Older != nil && q.Older.Contract == "" {
		q.Older.Contract = s.oldPQ
	}
}

// (The addresses in s.use aren't checked again for the older ones: the file
// only has them because this program used them.)

// Still says whether a saved vault's contract is the one in use for it.
func (s savedOn) Still(c, q *EthEngine, pq bool, id *big.Int) bool {
	e, was, old := c, s.main, s.oldMain
	if pq {
		e, was, old = q, s.pq, s.oldPQ
	}
	if e.At(id) != e {
		was = old
	}
	return was != "" && strings.EqualFold(was, e.At(id).Contract)
}

// OlderOf is where e's older contract is ("" if there's none).
func OlderOf(e *EthEngine) string {
	if e == nil || e.Older == nil {
		return ""
	}
	return e.Older.Contract
}

// KeptOld is where the contracts before the ones in use are, from the chains
// program's file on them (its record from before there were two versions, or
// what it wrote down since).
func KeptOld(path string) (main, pq string) {
	r := readContractRec(path)
	main, pq = r.Old, r.OldPQ
	if main == "" && r.Code == BinHash(CastleVaultOldBin) {
		main = r.Contract
	}
	if pq == "" && r.PQCode == BinHash(CastleVaultPQOldBin) {
		pq = r.PQ
	}
	return main, pq
}
