package main

// One-time hash-based signatures for the quantum-resistant EVM vault
// (contract/CastleVaultPQ.sol). This is our own build in the style of XMSS,
// not a certified implementation:
//
//   - a WOTS+ one-time key signs a 32-byte message: 64 four-bit digits plus a
//     3-digit checksum, so 67 hash chains of 15 steps (keccak256, which the
//     contract can compute cheaply);
//   - 1,024 one-time keys ("pages") sit in a Merkle tree, and the book's
//     public key is one 32-byte root;
//   - every hash is tweaked with a public seed and the position it is for
//     (page, chain, step or tree node), as in XMSS and SPHINCS+.
//
// A page may sign ONE message. Signing two different messages with the same
// page gives away enough of that page's chains to forge other signatures
// from it. Whoever holds a book must record a page as used, in its saved
// file, before the signature leaves the program (vault_eth_quantum.go does).
//
// Breaking ECDSA doesn't help against these signatures: forging one needs
// breaking keccak256 (preimages), which a quantum computer only speeds up
// from 2^256 to about 2^128 work.
//
// Test networks only. Not audited.

import (
	"crypto/rand"
	"encoding/binary"
	"hash"
	"math/big"
	"runtime"
	"sync"
	"time"

	"golang.org/x/crypto/sha3"
)

const (
	pqHeight = 10
	pqPages  = 1 << pqHeight // one-time keys per book
	pqLen1   = 64            // message digits, 4 bits each
	pqLen    = pqLen1 + 3    // plus 3 checksum digits
	pqSigLen = 64 + pqLen*32 + pqHeight*32
)

// The kinds of position a hash is tweaked with (first byte of the word).
const (
	pqSecret = 0 // a chain's secret start, from the book's secret seed
	pqStep   = 1 // one step along a chain: page, chain, step
	pqLeaf   = 2 // a page's 67 chain ends hashed into its leaf
	pqNode   = 3 // a tree node: height, index
	pqRoot   = 4 // the root with the public seed: the book's public key
)

// pqAdrs is a position as one 32-byte word: kind in the top byte, then
// a, b and c in the lowest 96 bits (kind<<248 | a<<64 | b<<32 | c).
func pqAdrs(kind byte, a, b, c uint32) []byte {
	w := make([]byte, 32)
	w[0] = kind
	binary.BigEndian.PutUint32(w[20:], a)
	binary.BigEndian.PutUint32(w[24:], b)
	binary.BigEndian.PutUint32(w[28:], c)
	return w
}

// pqHasher reuses one keccak state (hashing ~a million short inputs to build
// a book).
type pqHasher struct {
	h   hash.Hash
	buf [96]byte
}

func newPQHasher() *pqHasher { return &pqHasher{h: sha3.NewLegacyKeccak256()} }

func (p *pqHasher) sum(parts ...[]byte) []byte {
	p.h.Reset()
	for _, x := range parts {
		p.h.Write(x)
	}
	return p.h.Sum(nil)
}

// chain runs steps from..to-1 of chain ch on page leaf, starting from x.
func (p *pqHasher) chain(pub []byte, leaf, ch uint32, x []byte, from, to int) []byte {
	if from >= to {
		return append([]byte{}, x...)
	}
	copy(p.buf[0:32], pub)
	copy(p.buf[64:96], x)
	a := pqAdrs(pqStep, leaf, ch, 0)
	for j := from; j < to; j++ {
		binary.BigEndian.PutUint32(a[28:], uint32(j))
		copy(p.buf[32:64], a)
		p.h.Reset()
		p.h.Write(p.buf[:])
		p.h.Sum(p.buf[64:64])
	}
	return append([]byte{}, p.buf[64:96]...)
}

func (p *pqHasher) secret(seed []byte, leaf, ch uint32) []byte {
	return p.sum(seed, pqAdrs(pqSecret, leaf, ch, 0))
}

// leaf is page l's public key, hashed to 32 bytes.
func (p *pqHasher) leaf(seed, pub []byte, l uint32) []byte {
	ends := make([][]byte, 0, pqLen+2)
	ends = append(ends, pub, pqAdrs(pqLeaf, l, 0, 0))
	for i := uint32(0); i < pqLen; i++ {
		ends = append(ends, p.chain(pub, l, i, p.secret(seed, l, i), 0, 15))
	}
	return p.sum(ends...)
}

func (p *pqHasher) node(pub []byte, height, index uint32, left, right []byte) []byte {
	return p.sum(pub, pqAdrs(pqNode, 0, height, index), left, right)
}

func (p *pqHasher) root(pub, top []byte) []byte {
	return p.sum(pub, pqAdrs(pqRoot, 0, 0, 0), top)
}

// pqDigits splits a message into 64 digits (high half of each byte first)
// and appends the checksum: the sum of 15-digit, as 3 digits. Making a
// message digit bigger always makes the checksum smaller, so a signature
// can't be stretched to another message by hashing further along a chain.
func pqDigits(msg []byte) [pqLen]int {
	var d [pqLen]int
	csum := 0
	for i := 0; i < 32; i++ {
		d[2*i], d[2*i+1] = int(msg[i]>>4), int(msg[i]&15)
	}
	for i := 0; i < pqLen1; i++ {
		csum += 15 - d[i]
	}
	d[64], d[65], d[66] = csum>>8&15, csum>>4&15, csum&15
	return d
}

// pqBook is one side's book of 1,024 one-time keys for one vault.
type pqBook struct {
	seed []byte // secret: every key follows from it
	pub  []byte // public seed
	next int    // first page not used yet

	mu     sync.Mutex
	levels [][][]byte // the tree, leaves first (rebuilt from seed when needed; not saved)
	key    []byte     // the book's public key (root)
}

func newPQBook() *pqBook {
	seed := make([]byte, 32)
	if _, err := rand.Read(seed); err != nil {
		panic(err)
	}
	return pqBookFrom(seed, 0)
}

func pqBookFrom(seed []byte, next int) *pqBook {
	return &pqBook{seed: seed, pub: keccak([]byte("castlekeep-pq-public-seed"), seed), next: next}
}

// build makes the tree: 1,024 pages x 67 chains x 15 steps, about a million
// hashes (a fraction of a second here, a few seconds in a browser).
func (b *pqBook) build() {
	if b.levels != nil {
		return
	}
	leaves := make([][]byte, pqPages)
	workers := runtime.NumCPU()
	if workers > 16 {
		workers = 16
	}
	var wg sync.WaitGroup
	for k := 0; k < workers; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			h := newPQHasher()
			for l := k; l < pqPages; l += workers {
				leaves[l] = h.leaf(b.seed, b.pub, uint32(l))
				if runtime.GOOS == "js" && l%32 == 31 {
					time.Sleep(time.Millisecond) // lets a browser page update meanwhile
				}
			}
		}(k)
	}
	wg.Wait()
	h := newPQHasher()
	levels := [][][]byte{leaves}
	for height := uint32(1); height <= pqHeight; height++ {
		below := levels[len(levels)-1]
		up := make([][]byte, len(below)/2)
		for i := range up {
			up[i] = h.node(b.pub, height, uint32(i), below[2*i], below[2*i+1])
		}
		levels = append(levels, up)
	}
	b.levels = levels
	b.key = h.root(b.pub, levels[pqHeight][0])
}

// Key is the book's public key, the 32 bytes the contract records.
func (b *pqBook) Key() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.key == nil {
		b.build()
	}
	return append([]byte{}, b.key...)
}

// left is how many pages are still unused.
func (b *pqBook) left() int { return pqPages - b.next }

// signPage signs msg with one page. The caller has recorded the page as used.
func (b *pqBook) signPage(page int, msg []byte) []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.build()
	d := pqDigits(msg)
	h := newPQHasher()
	sig := make([]byte, 0, pqSigLen)
	sig = append(sig, b.pub...)
	sig = append(sig, word(big.NewInt(int64(page)).Bytes())...)
	for i := 0; i < pqLen; i++ {
		sig = append(sig, h.chain(b.pub, uint32(page), uint32(i), h.secret(b.seed, uint32(page), uint32(i)), 0, d[i])...)
	}
	idx := page
	for lvl := 0; lvl < pqHeight; lvl++ {
		sig = append(sig, b.levels[lvl][idx^1]...)
		idx >>= 1
	}
	return sig
}

// pqPage reads the page number out of a signature (-1 if it isn't one).
func pqPage(sig []byte) int {
	if len(sig) != pqSigLen {
		return -1
	}
	n := new(big.Int).SetBytes(sig[32:64])
	if !n.IsInt64() || n.Int64() >= pqPages {
		return -1
	}
	return int(n.Int64())
}

// pqVerify checks sig on msg against a book's public key, the same way
// CastleVaultPQ.verify does.
func pqVerify(key, msg, sig []byte) bool {
	page := pqPage(sig)
	if page < 0 || len(msg) != 32 || len(key) != 32 {
		return false
	}
	pub := sig[0:32]
	d := pqDigits(msg)
	h := newPQHasher()
	ends := make([][]byte, 0, pqLen+2)
	ends = append(ends, pub, pqAdrs(pqLeaf, uint32(page), 0, 0))
	for i := 0; i < pqLen; i++ {
		x := sig[64+32*i : 96+32*i]
		ends = append(ends, h.chain(pub, uint32(page), uint32(i), x, d[i], 15))
	}
	node := h.sum(ends...)
	idx := page
	path := sig[64+pqLen*32:]
	for lvl := 0; lvl < pqHeight; lvl++ {
		sib := path[32*lvl : 32*lvl+32]
		if idx&1 == 0 {
			node = h.node(pub, uint32(lvl+1), uint32(idx>>1), node, sib)
		} else {
			node = h.node(pub, uint32(lvl+1), uint32(idx>>1), sib, node)
		}
		idx >>= 1
	}
	return string(h.root(pub, node)) == string(key)
}
