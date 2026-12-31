package nodes

// The wallet's own addresses on Bitcoin and Litecoin (separate programs and
// the browser wallet). Each coin has a key chain (BIP32) giving a new SegWit
// v0 address (P2WPKH) for every use: receiving, change, and each vault's
// payouts. Such an address shows only a hash of its key until coins are
// spent from it, unlike a Taproot address.
//
// The wallet's first key (wc.key, a Taproot address, wc.pay) stays: wallets
// made before this received coins there, and those coins are spent like any
// other. New coins don't go there any more.
//
// Test networks only. Not audited.

import (
	"bytes"
	"fmt"

	"castlekeep-console/basics"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/btcutil/hdkeychain"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// HDLookahead: addresses past the last one handed out that still count as
// the wallet's (a backup restored from before they were handed out).
const HDLookahead = 20

// hdWallet is a wallet's key chain on one coin.
type hdWallet struct {
	Seed    []byte
	branch  *hdkeychain.ExtendedKey // root/0: the addresses
	Next    uint32                  // the first address number not handed out yet
	Recv    int                     // the address shown for receiving, or -1
	Shown   []uint32                // every address shown for receiving (signet looks these up now and then)
	scripts map[string]uint32       // address script -> number, for numbers below next+HDLookahead
	byNum   map[uint32][]byte
}

func NewHDWallet(seed []byte, next uint32, recv int, shown []uint32) (*hdWallet, error) {
	if seed == nil {
		seed = basics.Random(32)
	}
	root, err := hdkeychain.NewMaster(seed, ChainParams)
	if err != nil {
		return nil, err
	}
	b, err := root.Derive(0)
	if err != nil {
		return nil, err
	}
	h := &hdWallet{Seed: seed, branch: b, Next: next, Recv: recv, Shown: shown, scripts: map[string]uint32{}, byNum: map[uint32][]byte{}}
	h.extend()
	return h, nil
}

// extend makes sure every number below next+HDLookahead is known.
func (h *hdWallet) extend() {
	for i := uint32(0); i < h.Next+HDLookahead; i++ {
		h.Script(i)
	}
}

func (h *hdWallet) child(i uint32) *hdkeychain.ExtendedKey {
	k, err := h.branch.Derive(i)
	if err != nil {
		panic(err) // an invalid child: about 1 in 2^127
	}
	return k
}

func (h *hdWallet) Script(i uint32) []byte {
	if s, ok := h.byNum[i]; ok {
		return s
	}
	pk, err := h.child(i).ECPubKey()
	if err != nil {
		panic(err)
	}
	s := P2wpkh(pk.SerializeCompressed())
	h.byNum[i], h.scripts[string(s)] = s, i
	return s
}

func (h *hdWallet) key(i uint32) *btcec.PrivateKey {
	k, err := h.child(i).ECPrivKey()
	if err != nil {
		panic(err)
	}
	return k
}

// Fresh hands out a new address.
func (h *hdWallet) Fresh() []byte {
	s := h.Script(h.Next)
	h.Next++
	h.extend()
	return s
}

// Receive is the address to show for receiving: new until coins arrive.
func (h *hdWallet) Receive() []byte {
	if h.Recv < 0 {
		h.Recv = int(h.Next)
		h.Shown = append(h.Shown, h.Next)
		h.Fresh()
	}
	return h.Script(uint32(h.Recv))
}

// Used notes that coins arrived at script: past addresses move next on, and
// the receive address is replaced by a new one.
func (h *hdWallet) Used(script []byte) {
	i, ok := h.scripts[string(script)]
	if !ok {
		return
	}
	if i >= h.Next {
		h.Next = i + 1
		h.extend()
	}
	if h.Recv == int(i) {
		h.Recv = -1
	}
}

// ------------------------------------------------------------------ the wallet's coins

// ScriptAddr is an address script as text (any SegWit or Taproot address).
func ScriptAddr(script []byte, params *chaincfg.Params) (btcutil.Address, error) {
	_, addrs, _, err := txscript.ExtractPkScriptAddrs(script, params)
	if err != nil || len(addrs) != 1 {
		return nil, fmt.Errorf("not an address")
	}
	return addrs[0], nil
}

// IsSeenID: the node knows the transaction that made this output.
func (c *ChainConn) IsSeenID(op wire.OutPoint) bool {
	_, ok := c.Seen(op.Hash)
	return ok
}

// VaultKey is the key for a vault whose payout address is the wallet's
// number n (each vault gets a new one).
func (h *hdWallet) VaultKey(n uint32) *btcec.PrivateKey {
	k, _ := btcec.PrivKeyFromBytes(basics.MacOf(h.Seed, fmt.Sprintf("castlekeep-vault-key-1/%d", n)))
	return k
}

// SkipTo notes that the wallet's address number i, and those before it, were
// handed out already.
func (h *hdWallet) SkipTo(i uint32) {
	if i >= h.Next {
		h.Next = i + 1
		h.extend()
	}
	if h.Recv == int(i) {
		h.Recv = -1
	}
}

// NumberOf finds an address of ours, also one handed out well after this
// file was saved.
func (h *hdWallet) NumberOf(script []byte) (uint32, bool) {
	for i := uint32(0); i < h.Next+10*HDLookahead; i++ {
		if bytes.Equal(h.Script(i), script) {
			return i, true
		}
	}
	return 0, false
}
