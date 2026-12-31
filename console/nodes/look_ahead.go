package nodes

// Looking at the chains without holding up the wallets. The exchange looks at
// its vaults every second and the watchtower every three. Each used to ask
// the nodes about one vault after another while nobody could trade. Now they
// ask first, several things at a time and without the lock, and use the
// answers when they take it (lookAhead). And they only ask about a vault
// where nothing is going on if something can have changed:
//
//   - Bitcoin and Litecoin: every vault at each new block; in between,
//     QuietMost at a time in turn, for requests still waiting for a block.
//   - EVM chains on this computer: every vault at each new block.
//   - Public EVM networks and Solana: in turn, so the public nodes aren't
//     asked too much, and always several times within the exit window.
//
// Vaults with an exit under way are looked at every time.
//
// Test networks only. Not audited.

import (
	"math/big"
	"sort"
	"time"

	"castlekeep-console/basics"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// Turns takes names a few at a time, in turn.
type Turns struct {
	last string
	at   time.Time
}

// next picks from names (sorted here): all of them if they're no more than
// most, else the next most, once every so often.
func (r *Turns) next(names []string, most int, every time.Duration, now time.Time) []string {
	if len(names) <= most {
		return names
	}
	if now.Sub(r.at) < every {
		return nil
	}
	r.at = now
	sort.Strings(names)
	from := sort.SearchStrings(names, r.last)
	if from < len(names) && names[from] == r.last {
		from++
	}
	out := make([]string, 0, most)
	for i := 0; i < most; i++ {
		out = append(out, names[(from+i)%len(names)])
	}
	r.last = out[most-1]
	return out
}

// publicTurn is how many of n vaults to read every CacheFor, so each gets its
// turn at least four times within the shortest exit window (in seconds).
func publicTurn(n int, window int64) int {
	if window < 60 {
		window = 60
	}
	return max(basics.PublicMost, int(int64(n)*4*int64(CacheFor/time.Second+1)/window)+1)
}

// ------------------------------------------------------------------ Bitcoin and Litecoin

// seenAnswer is what the node said about a transaction (seen).
type seenAnswer struct {
	confs int64
	ok    bool
}

// txAsk asks the node about transactions, several at a time (no lock).
func (c *ChainConn) txAsk(ids []chainhash.Hash) map[chainhash.Hash]seenAnswer {
	got := make([]seenAnswer, len(ids))
	reads := make([]func(), len(ids))
	for i := range ids {
		i := i
		reads[i] = func() { got[i].confs, got[i].ok = c.seenNow(ids[i]) }
	}
	basics.AllAtOnce(reads)
	out := make(map[chainhash.Hash]seenAnswer, len(ids))
	for i, id := range ids {
		out[id] = got[i]
	}
	return out
}

// nodeWaits is how long a round waits for a node to say which block is the
// newest. (Its client tries a node that's gone for half a minute.)
const nodeWaits = 10 * time.Second

// HeightSoon is height, or 0 if the node takes too long.
func (c *ChainConn) HeightSoon() int64 {
	got := make(chan int64, 1)
	go func() { got <- c.Height() }()
	select {
	case h := <-got:
		return h
	case <-time.After(nodeWaits):
		return 0
	}
}

// UTXOLook is one Bitcoin or Litecoin chain's part of a round.
type UTXOLook struct {
	C      *ChainConn
	Names  []string // quiet vaults
	Busy   []string // the others
	Asks   map[string][]chainhash.Hash
	Looked int64
	Turn   *Turns

	Due    map[string]bool // whose turn it is (nil: the node didn't answer)
	Height int64           // to remember, if the node answered everything
	Said   map[chainhash.Hash]seenAnswer
}

func (l *UTXOLook) Ask(now time.Time) {
	quiet, h := l.C.Quiet.Load(), l.C.HeightSoon()
	if h <= 0 { // the node isn't answering: this chain is left out (due nil), so it can't hold up the others
		l.Height = -1
		return
	}
	most := basics.QuietMost
	if h != l.Looked {
		most = len(l.Names)
	}
	due := append(l.Turn.next(l.Names, most, 0, now), l.Busy...)
	l.Due = make(map[string]bool, len(due))
	var ids []chainhash.Hash
	for _, name := range due {
		l.Due[name] = true
		ids = append(ids, l.Asks[name]...)
	}
	l.Said = l.C.txAsk(ids)
	if l.Height = h; l.C.Quiet.Load() != quiet {
		l.Height = -1 // look at every vault again next time
	}
}

// ------------------------------------------------------------------ EVM chains and Solana

// VaultReader reads a vault later, without the lock (the contract's address
// is noted now, while it's held).
func (e *EthEngine) VaultReader(id *big.Int) func() (EthChainVault, error) {
	if e.Sol != nil {
		return func() (EthChainVault, error) { return e.SolReadVault(id) }
	}
	contract := e.Contract
	return func() (EthChainVault, error) { return e.ReadVaultAt(contract, id) }
}

// EVMLook is one EVM chain's part of a round.
type EVMLook struct {
	C      *EthEngine
	Names  []string // quiet vaults
	Busy   []string // the others, and new ones
	Reads  map[string]func() (EthChainVault, error)
	More   []func() // other things to read ahead (public networks: they're kept a few seconds)
	Looked int64
	Window int64 // the shortest exit window, in seconds
	Turn   *Turns

	Height int64
	Said   map[string]EthChainVault
}

func (l *EVMLook) Ask(now time.Time) {
	var due []string
	if l.C.Public || l.C.Sol != nil {
		due = l.Turn.next(l.Names, publicTurn(len(l.Names), l.Window), CacheFor, now)
	} else if len(l.Names) > 0 {
		if l.Height = l.C.Height(); l.Height != l.Looked || l.Height == 0 {
			due = l.Names
		}
	}
	due = append(append([]string(nil), due...), l.Busy...)
	got, ok := make([]EthChainVault, len(due)), make([]bool, len(due))
	reads := l.More
	for i, name := range due {
		i, read := i, l.Reads[name]
		reads = append(reads, func() {
			cv, err := read()
			got[i], ok[i] = cv, err == nil
		})
	}
	basics.AllAtOnce(reads)
	l.Said = make(map[string]EthChainVault, len(due))
	for i, name := range due {
		if ok[i] {
			l.Said[name] = got[i]
		} else {
			l.Height = -1 // look at every vault again next time
		}
	}
}
