package main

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
// contracts start at firstVault, so a vault's number says where it is: at(id)
// is the engine for its contract.
//
// Test networks only. Not audited.

import (
	_ "embed"
	"math/big"
	"strings"
)

//go:embed contract/CastleVault.bin
var castleVaultOldBin string

//go:embed contract/CastleVaultPQ.bin
var castleVaultPQOldBin string

// firstVault is the first vault's number on the new contracts. (The old ones
// would need a million vaults to get there.)
const firstVault = 1_000_000

func onOldContract(id *big.Int) bool { return id != nil && id.Cmp(big.NewInt(firstVault)) < 0 }

// at is the engine for the contract that vault id is on: this one, or the
// version before it.
func (e *EthEngine) at(id *big.Int) *EthEngine {
	if e.older != nil && onOldContract(id) {
		return e.older
	}
	return e
}

// withOlder adds the engine for the contract before c's, at addr ("": there is
// none that we know of). Same node, same keys.
func withOlder(c *EthEngine, addr, bin string) {
	if c.sol != nil || c.dollars {
		return
	}
	id := ""
	if c.chainID != nil {
		id = c.chainID.String()
	}
	o := newEthLight(EthEndpoint{URL: c.url, Contract: addr, Client: c.client, ChainID: id,
		ExitDelay: c.cfg.ExitDelay, SignLocally: c.signLocal, Public: c.public})
	o.signer, o.out, o.sender, o.shared, o.bin = c.signer, c.out, c.sender, c.reads(), bin
	c.older = o
}

// sendsAs: this engine's transactions come from addr (and its older one's).
func (e *EthEngine) sendsAs(addr string) {
	e.sender = addr
	if e.older != nil {
		e.older.sender = addr
	}
}

// savedOn says which contracts a saved file's vaults are on. Files from before
// the new contracts (no Ver) have the old ones' addresses in the usual place.
type savedOn struct{ main, pq, oldMain, oldPQ string }

// contractsVer marks files that know both versions.
const contractsVer = 2

func savedContracts(chain string, ver int, main, pq, oldMain, oldPQ string) savedOn {
	if ver < contractsVer && chain != usdID && chain != solID {
		return savedOn{oldMain: main, oldPQ: pq}
	}
	return savedOn{main, pq, oldMain, oldPQ}
}

// use fills in contracts the chains program doesn't know (any more) from the
// file, on a public network. (On a private one that means a new chain.)
func (s savedOn) use(c, q *EthEngine) {
	if !c.public {
		return
	}
	if c.contract == "" && s.main != "" && c.codeOK(s.main) {
		c.contract = s.main
	}
	if q.contract == "" && s.pq != "" && q.pqCodeOK(s.pq) {
		q.contract = s.pq
	}
	if c.older != nil && c.older.contract == "" {
		c.older.contract = s.oldMain
	}
	if q.older != nil && q.older.contract == "" {
		q.older.contract = s.oldPQ
	}
}

// (The addresses in s.use aren't checked again for the older ones: the file
// only has them because this program used them.)

// still says whether a saved vault's contract is the one in use for it.
func (s savedOn) still(c, q *EthEngine, pq bool, id *big.Int) bool {
	e, was, old := c, s.main, s.oldMain
	if pq {
		e, was, old = q, s.pq, s.oldPQ
	}
	if e.at(id) != e {
		was = old
	}
	return was != "" && strings.EqualFold(was, e.at(id).contract)
}

// olderOf is where e's older contract is ("" if there's none).
func olderOf(e *EthEngine) string {
	if e == nil || e.older == nil {
		return ""
	}
	return e.older.contract
}

// isContract: addr is one of the vault contracts here.
func (we *wEth) isContract(addr string) bool {
	for _, e := range []*EthEngine{we.c, we.q} {
		if e != nil && (e.contract != "" && strings.EqualFold(addr, e.contract) || olderOf(e) != "" && strings.EqualFold(addr, olderOf(e))) {
			return true
		}
	}
	return false
}

// keptOld is where the contracts before the ones in use are, from the chains
// program's file on them (its record from before there were two versions, or
// what it wrote down since).
func keptOld(path string) (main, pq string) {
	r := readContractRec(path)
	main, pq = r.Old, r.OldPQ
	if main == "" && r.Code == binHash(castleVaultOldBin) {
		main = r.Contract
	}
	if pq == "" && r.PQCode == binHash(castleVaultPQOldBin) {
		pq = r.PQ
	}
	return main, pq
}
