package rules

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"

	"castlekeep-console/nodes"
)

const reservesTag = "castlekeep-reserves-1:" // in front of the digest in the recording transaction

// ReserveLeaf is one account's entry in a snapshot.
type ReserveLeaf struct {
	Salt    []byte // 32 random bytes, new in every snapshot, so the tree doesn't show who is in it
	Account string
	CashSeq int64 // how many times the account's cash had changed
	Cash    int64 // cents
	Vaults  []ReserveVault
}

// ReserveVault is the account's side of one open vault.
type ReserveVault struct {
	Chain, Vault string
	State        int   // the state's number
	User         int64 // the account's side in that state
}

// ReserveAsset is one open vault's coins on its chain.
type ReserveAsset struct {
	Chain    string
	Tx       string `json:",omitempty"` // Bitcoin, Litecoin: the vault's output
	Vout     uint32 `json:",omitempty"`
	Contract string `json:",omitempty"` // EVM: the contract and the vault's number on it
	ID       string `json:",omitempty"`
	Sats     int64
}

// ReserveStep is one step of the path from a leaf to the root: the other
// branch's hash and totals.
type ReserveStep struct {
	Hash []byte
	Sums []int64
	Left bool // the other branch is on the left
}

// ReserveAnchor is the transaction that records a snapshot's digest.
type ReserveAnchor struct {
	Chain    string
	From     string `json:",omitempty"`
	Tx       string `json:",omitempty"`
	Status   string // "waiting", "recorded", "failed" or "not sent"
	Note     string `json:",omitempty"`
	Explorer string `json:",omitempty"` // public networks: the block explorer
}

// ReservesSnap is what anyone may see of a snapshot.
type ReservesSnap struct {
	N        int
	Time     string   // RFC 3339, UTC
	Columns  []string // "cash", then the chains
	Root     string   // hex
	Sums     []int64  // per column: cents for cash, coin units (1e-8) for the chains
	Accounts int
	Assets   []ReserveAsset
	Digest   string         // hex: sha256 of everything above, recorded on a chain
	Anchor   *ReserveAnchor `json:",omitempty"`
}

type ReservesResp struct {
	On        bool
	Snaps     []ReservesSnap    // newest first
	Tickers   map[string]string // chain -> ticker
	Names     map[string]string // chain -> name
	Explorers map[string]string // chain -> block explorer (public networks)
}

type ReservesProofReq struct {
	Account string
	N       int // 0: the newest
}

type ReservesProofResp struct {
	N     int
	Found bool // false: the snapshot owes this account nothing
	Leaf  ReserveLeaf
	Path  []ReserveStep
}

func resInt(b []byte, v int64) []byte { return binary.BigEndian.AppendUint64(b, uint64(v)) }
func resStr(b []byte, s string) []byte {
	return append(binary.BigEndian.AppendUint32(b, uint32(len(s))), s...)
}

type ResNode struct {
	Hash []byte
	Sums []int64
}

func ResCol(cols []string, c string) int {
	for i, x := range cols {
		if x == c {
			return i
		}
	}
	return -1
}

// ResLeaf is a leaf's hash and totals: its cash, then its side of the
// vaults on each chain.
func ResLeaf(l ReserveLeaf, cols []string) (ResNode, error) {
	if len(l.Salt) != 32 {
		return ResNode{}, errors.New("an entry's salt isn't 32 bytes")
	}
	if l.Cash < 0 || l.CashSeq < 0 {
		return ResNode{}, errors.New("an entry has a negative amount")
	}
	sums := make([]int64, len(cols))
	sums[0] = l.Cash
	b := append([]byte{0}, l.Salt...)
	b = resStr(b, l.Account)
	b = resInt(b, l.CashSeq)
	b = resInt(b, l.Cash)
	b = resInt(b, int64(len(l.Vaults)))
	for _, v := range l.Vaults {
		i := ResCol(cols, v.Chain)
		if i < 1 || v.User < 0 || v.State < 0 || sums[i]+v.User < sums[i] {
			return ResNode{}, errors.New("an entry has a vault on an unknown chain or a negative amount")
		}
		sums[i] += v.User
		b = resStr(b, v.Chain)
		b = resStr(b, v.Vault)
		b = resInt(b, int64(v.State))
		b = resInt(b, v.User)
	}
	h := sha256.Sum256(b)
	return ResNode{h[:], sums}, nil
}

func resEmpty(n int) ResNode {
	h := sha256.Sum256([]byte{2})
	return ResNode{h[:], make([]int64, n)}
}

// resJoin is a parent: its hash covers both children's hashes and totals,
// and its totals are their sums. No total may be negative, so a branch
// can't hide what another owes.
func resJoin(l, r ResNode) (ResNode, error) {
	if len(l.Hash) != 32 || len(r.Hash) != 32 || len(l.Sums) != len(r.Sums) {
		return ResNode{}, errors.New("a branch has the wrong size")
	}
	b := append([]byte{1}, l.Hash...)
	for _, s := range l.Sums {
		b = resInt(b, s)
	}
	b = append(b, r.Hash...)
	for _, s := range r.Sums {
		b = resInt(b, s)
	}
	sums := make([]int64, len(l.Sums))
	for i := range sums {
		if l.Sums[i] < 0 || r.Sums[i] < 0 || l.Sums[i]+r.Sums[i] < l.Sums[i] {
			return ResNode{}, errors.New("a branch has a negative total")
		}
		sums[i] = l.Sums[i] + r.Sums[i]
	}
	h := sha256.Sum256(b)
	return ResNode{h[:], sums}, nil
}

// ResTree builds every level of the tree, leaves first, padded with empty
// leaves to a power of two.
func ResTree(nodes []ResNode, cols int) ([][]ResNode, error) {
	size := 1
	for size < len(nodes) {
		size *= 2
	}
	level := append([]ResNode{}, nodes...)
	for len(level) < size {
		level = append(level, resEmpty(cols))
	}
	levels := [][]ResNode{level}
	for len(level) > 1 {
		next := make([]ResNode, len(level)/2)
		for i := range next {
			n, err := resJoin(level[2*i], level[2*i+1])
			if err != nil {
				return nil, err
			}
			next[i] = n
		}
		levels = append(levels, next)
		level = next
	}
	return levels, nil
}

func ResPathOf(levels [][]ResNode, i int) []ReserveStep {
	var path []ReserveStep
	for _, level := range levels[:len(levels)-1] {
		sib := i ^ 1
		path = append(path, ReserveStep{Hash: level[sib].Hash, Sums: level[sib].Sums, Left: sib < i})
		i /= 2
	}
	return path
}

// ResVerify climbs from a leaf along the path and compares with the root.
func ResVerify(leaf ResNode, path []ReserveStep, root ResNode) error {
	if len(path) > 40 {
		return errors.New("the path is too long")
	}
	n := leaf
	for _, s := range path {
		var err error
		if s.Left {
			n, err = resJoin(ResNode{s.Hash, s.Sums}, n)
		} else {
			n, err = resJoin(n, ResNode{s.Hash, s.Sums})
		}
		if err != nil {
			return err
		}
	}
	if !bytes.Equal(n.Hash, root.Hash) || len(n.Sums) != len(root.Sums) {
		return errors.New("the path doesn't lead to the published root")
	}
	for i := range n.Sums {
		if n.Sums[i] != root.Sums[i] {
			return errors.New("the path doesn't add up to the published totals")
		}
	}
	return nil
}

// CountRoot is the snapshot's published root as a node.
func (s ReservesSnap) CountRoot() (ResNode, error) {
	h, err := hex.DecodeString(s.Root)
	if err != nil || len(h) != 32 || len(s.Sums) != len(s.Columns) || len(s.Columns) == 0 || s.Columns[0] != "cash" {
		return ResNode{}, errors.New("the snapshot's root is malformed")
	}
	return ResNode{h, s.Sums}, nil
}

// CountDigest is the sha256 of everything the page shows about the snapshot
// except the record itself; this is what goes on the chain.
func (s ReservesSnap) CountDigest() []byte {
	b := []byte(reservesTag)
	b = resInt(b, int64(s.N))
	b = resStr(b, s.Time)
	b = resInt(b, int64(len(s.Columns)))
	for _, c := range s.Columns {
		b = resStr(b, c)
	}
	b = resStr(b, s.Root)
	b = resInt(b, int64(len(s.Sums)))
	for _, v := range s.Sums {
		b = resInt(b, v)
	}
	b = resInt(b, int64(s.Accounts))
	b = resInt(b, int64(len(s.Assets)))
	for _, a := range s.Assets {
		b = resStr(b, a.Chain)
		b = resStr(b, a.Tx)
		b = resInt(b, int64(a.Vout))
		b = resStr(b, a.Contract)
		b = resStr(b, a.ID)
		b = resInt(b, a.Sats)
	}
	h := sha256.Sum256(b)
	return h[:]
}

// AnchorData is the recording transaction's data: the tag, then the digest.
func AnchorData(digest []byte) string {
	return "0x" + hex.EncodeToString(append([]byte(reservesTag), digest...))
}

func (a ReserveAsset) Same(b ReserveAsset) bool {
	return a.Chain == b.Chain && a.Tx == b.Tx && a.Vout == b.Vout && strings.EqualFold(a.Contract, b.Contract) && a.ID == b.ID
}

// ReserveOut is the newest generation of a Bitcoin or Litecoin vault whose
// output is still unspent, and its amount; nil when there's no deposit yet
// or an exit has started.
// (nil: none, it's in an exit or closed; an error: the node didn't answer.)
func ReserveOut(c *nodes.ChainConn, gens []*Vgen) (*Vgen, int64, error) {
	for i := len(gens) - 1; i >= 0; i-- {
		if a, ok := c.Unspent(gens[i].VaultOut); ok {
			return gens[i], a, nil
		} else if !c.Spent(gens[i].VaultOut) {
			return nil, 0, errors.New("the node isn't answering")
		}
	}
	return nil, 0, nil
}
