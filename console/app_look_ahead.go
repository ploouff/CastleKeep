package main

// Looking at the chains without holding up the wallets. The exchange looks at
// its vaults every second and the watchtower every three. Each used to ask
// the nodes about one vault after another while nobody could trade. Now they
// ask first, several things at a time and without the lock, and use the
// answers when they take it (lookAhead). And they only ask about a vault
// where nothing is going on if something can have changed:
//
//   - Bitcoin and Litecoin: every vault at each new block; in between,
//     quietMost at a time in turn, for requests still waiting for a block.
//   - EVM chains on this computer: every vault at each new block.
//   - Public EVM networks and Solana: in turn, so the public nodes aren't
//     asked too much, and always several times within the exit window.
//
// Vaults with an exit under way are looked at every time.
//
// Test networks only. Not audited.

import (
	"fmt"
	"math/big"
	"sort"
	"time"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

const (
	quietMost  = 50 // quiet Bitcoin and Litecoin vaults looked at per round between blocks
	publicMost = 8  // quiet vaults on a public network read at a time, at least
)

// turns takes names a few at a time, in turn.
type turns struct {
	last string
	at   time.Time
}

// next picks from names (sorted here): all of them if they're no more than
// most, else the next most, once every so often.
func (r *turns) next(names []string, most int, every time.Duration, now time.Time) []string {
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

// publicTurn is how many of n vaults to read every cacheFor, so each gets its
// turn at least four times within the shortest exit window (in seconds).
func publicTurn(n int, window int64) int {
	if window < 60 {
		window = 60
	}
	return max(publicMost, int(int64(n)*4*int64(cacheFor/time.Second+1)/window)+1)
}

// ------------------------------------------------------------------ Bitcoin and Litecoin

// seenAnswer is what the node said about a transaction (seen).
type seenAnswer struct {
	confs int64
	ok    bool
}

// txAsk asks the node about transactions, several at a time (no lock).
func (c *chainConn) txAsk(ids []chainhash.Hash) map[chainhash.Hash]seenAnswer {
	got := make([]seenAnswer, len(ids))
	reads := make([]func(), len(ids))
	for i := range ids {
		i := i
		reads[i] = func() { got[i].confs, got[i].ok = c.seenNow(ids[i]) }
	}
	allAtOnce(reads)
	out := make(map[chainhash.Hash]seenAnswer, len(ids))
	for i, id := range ids {
		out[id] = got[i]
	}
	return out
}

// nodeWaits is how long a round waits for a node to say which block is the
// newest. (Its client tries a node that's gone for half a minute.)
const nodeWaits = 10 * time.Second

// heightSoon is height, or 0 if the node takes too long.
func (c *chainConn) heightSoon() int64 {
	got := make(chan int64, 1)
	go func() { got <- c.height() }()
	select {
	case h := <-got:
		return h
	case <-time.After(nodeWaits):
		return 0
	}
}

// downErr: a coin's node isn't answering, so a request about a vault there
// isn't looked at (it would hold up everyone for half a minute). It's no
// refusal: something asked before may have happened, and the wallet asks again.
type downErr string

func (e downErr) Error() string { return string(e) }
func (e downErr) Unwrap() error { return errUser }

// quiet: nothing is going on at this vault, as far as the exchange has seen.
func (v *xVault) quiet() bool {
	return v.closed == "" && !v.exiting && (v.spliceTx == nil || v.spliceFinished)
}

// asks are the transactions the exchange looks for at an open vault.
func (v *xVault) asks() (ids []chainhash.Hash) {
	add := func(tx *wire.MsgTx) {
		if tx != nil {
			ids = append(ids, tx.TxHash())
		}
	}
	add(v.settleTx)
	if !v.spliceFinished {
		add(v.spliceTx)
	}
	for _, g := range v.gens {
		add(g.exitTx)
	}
	return
}

// utxoLook is one Bitcoin or Litecoin chain's part of a round.
type utxoLook struct {
	c      *chainConn
	names  []string // quiet vaults
	busy   []string // the others
	asks   map[string][]chainhash.Hash
	looked int64
	turn   *turns

	due    map[string]bool // whose turn it is (nil: the node didn't answer)
	height int64           // to remember, if the node answered everything
	said   map[chainhash.Hash]seenAnswer
}

func (l *utxoLook) ask(now time.Time) {
	quiet, h := l.c.quiet.Load(), l.c.heightSoon()
	if h <= 0 { // the node isn't answering: this chain is left out (due nil), so it can't hold up the others
		l.height = -1
		return
	}
	most := quietMost
	if h != l.looked {
		most = len(l.names)
	}
	due := append(l.turn.next(l.names, most, 0, now), l.busy...)
	l.due = make(map[string]bool, len(due))
	var ids []chainhash.Hash
	for _, name := range due {
		l.due[name] = true
		ids = append(ids, l.asks[name]...)
	}
	l.said = l.c.txAsk(ids)
	if l.height = h; l.c.quiet.Load() != quiet {
		l.height = -1 // look at every vault again next time
	}
}

// ------------------------------------------------------------------ EVM chains and Solana

// vaultReader reads a vault later, without the lock (the contract's address
// is noted now, while it's held).
func (e *EthEngine) vaultReader(id *big.Int) func() (ethChainVault, error) {
	if e.sol != nil {
		return func() (ethChainVault, error) { return e.solReadVault(id) }
	}
	contract := e.contract
	return func() (ethChainVault, error) { return e.readVaultAt(contract, id) }
}

// evmLook is one EVM chain's part of a round.
type evmLook struct {
	c      *EthEngine
	names  []string // quiet vaults
	busy   []string // the others, and new ones
	reads  map[string]func() (ethChainVault, error)
	more   []func() // other things to read ahead (public networks: they're kept a few seconds)
	looked int64
	window int64 // the shortest exit window, in seconds
	turn   *turns

	height int64
	said   map[string]ethChainVault
}

func (l *evmLook) ask(now time.Time) {
	var due []string
	if l.c.public || l.c.sol != nil {
		due = l.turn.next(l.names, publicTurn(len(l.names), l.window), cacheFor, now)
	} else if len(l.names) > 0 {
		if l.height = l.c.height(); l.height != l.looked || l.height == 0 {
			due = l.names
		}
	}
	due = append(append([]string(nil), due...), l.busy...)
	got, ok := make([]ethChainVault, len(due)), make([]bool, len(due))
	reads := l.more
	for i, name := range due {
		i, read := i, l.reads[name]
		reads = append(reads, func() {
			cv, err := read()
			got[i], ok[i] = cv, err == nil
		})
	}
	allAtOnce(reads)
	l.said = make(map[string]ethChainVault, len(due))
	for i, name := range due {
		if ok[i] {
			l.said[name] = got[i]
		} else {
			l.height = -1 // look at every vault again next time
		}
	}
}

// ------------------------------------------------------------------ the exchange's rounds

// lookAhead asks the nodes what the next round needs (x.mu not held; one
// round at a time). use puts the answers in place, with the lock.
func (x *Exchange) lookAhead(now time.Time) (use func()) {
	utxos, evms := map[string]*utxoLook{}, map[string]*evmLook{}
	x.mu.Lock()
	for id, xc := range x.chains {
		utxos[id] = &utxoLook{c: xc.c, asks: map[string][]chainhash.Hash{}, looked: xc.looked, turn: &xc.turn}
	}
	for id, v := range x.vaults {
		l := utxos[v.chain]
		if l == nil || !v.opened || len(v.gens) == 0 || v.closed != "" {
			continue
		}
		if l.asks[id] = v.asks(); v.quiet() {
			l.names = append(l.names, id)
		} else {
			l.busy = append(l.busy, id)
		}
	}
	for id, xe := range x.evm {
		l := &evmLook{c: xe.c, reads: map[string]func() (ethChainVault, error){}, looked: xe.looked, window: xe.delay, turn: &xe.turn}
		evms[id] = l
		if c := xe.c; c.public {
			l.more = append(l.more, func() { c.chainTime() })
			if addr := xe.addr; time.Since(xe.spareAt) >= spareEvery {
				l.more = append(l.more, func() { c.coinsOf(addr) })
			}
		}
		for key, v := range xe.vaults {
			if v.closed || len(v.states) == 0 {
				continue
			}
			l.reads[key] = xe.cv(v).vaultReader(v.id)
			if v.exiting || v.settling || !v.seen {
				l.busy = append(l.busy, key)
			} else {
				l.names = append(l.names, key)
			}
		}
	}
	x.mu.Unlock()

	var chains []func()
	for _, l := range utxos {
		chains = append(chains, func(l *utxoLook) func() { return func() { l.ask(now) } }(l))
	}
	for _, l := range evms {
		chains = append(chains, func(l *evmLook) func() { return func() { l.ask(now) } }(l))
	}
	allAtOnce(chains)
	return func() {
		for id, l := range utxos {
			xc := x.chains[id]
			xc.looked, xc.due, xc.c.ahead = l.height, l.due, l.said
			if down := l.due == nil; down != xc.down {
				if xc.down = down; down {
					fmt.Printf("%s: the node isn't answering. Its vaults wait; the other coins go on.\n", xc.cfg.Info.Name)
				} else {
					fmt.Printf("%s: the node answers again.\n", xc.cfg.Info.Name)
				}
			}
		}
		for id, l := range evms {
			x.evm[id].looked, x.evm[id].ahead = l.height, l.said
		}
	}
}

// ------------------------------------------------------------------ the watchtower's rounds

// lookAhead is the same for the watchtower (t.mu not held).
func (t *Tower) lookAhead(now time.Time) (use func()) {
	utxos, evms := map[string]*utxoLook{}, map[string]*evmLook{}
	t.mu.Lock()
	for id, tc := range t.chains {
		utxos[id] = &utxoLook{c: tc.c, asks: map[string][]chainhash.Hash{}, looked: tc.checked, turn: &turns{}}
	}
	for id, te := range t.evm {
		evms[id] = &evmLook{c: te.c, reads: map[string]func() (ethChainVault, error){}, looked: te.looked, window: te.window(), turn: &te.turn}
		if c := te.c; c.public {
			evms[id].more = []func(){func() { c.chainTime() }}
		}
	}
	for acct, tw := range t.wallets {
		for key, v := range tw.UTXO {
			l := utxos[v.Chain]
			if l == nil || v.Done {
				continue
			}
			name := acct + "/" + key
			l.names, l.asks[name] = append(l.names, name), v.asks()
		}
		for key, v := range tw.EVM {
			l, te := evms[v.Chain], t.evm[v.Chain]
			if l == nil || v.Done || v.Index < 0 {
				continue
			}
			id, ok := vaultNumber(v.Chain, v.VaultID)
			at := te.contractOf(v, id, ok)
			if !ok || at == "" || !te.knows(at, v.PQ) {
				continue // Tick checks the contract first
			}
			name := acct + "/" + key
			c := te.c
			if c.sol != nil {
				l.reads[name] = func() (ethChainVault, error) { return c.solReadVault(id) }
			} else {
				l.reads[name] = func() (ethChainVault, error) { return c.readVaultAt(at, id) }
			}
			if v.exiting || !v.seen {
				l.busy = append(l.busy, name)
			} else {
				l.names = append(l.names, name)
			}
		}
	}
	t.mu.Unlock()

	var chains []func()
	for _, l := range utxos {
		chains = append(chains, func(l *utxoLook) func() {
			return func() {
				if h := l.c.heightSoon(); h > 0 && h != l.looked { // (it looks once per block)
					l.ask(now)
				}
			}
		}(l))
	}
	for _, l := range evms {
		chains = append(chains, func(l *evmLook) func() { return func() { l.ask(now) } }(l))
	}
	allAtOnce(chains)
	return func() {
		for id, l := range utxos {
			tc := t.chains[id]
			if tc.c.ahead, tc.due = l.said, l.due != nil; tc.due {
				tc.checked = l.height
			}
		}
		for id, l := range evms {
			te := t.evm[id]
			te.looked, te.ahead, te.direct = l.height, l.said, 0
		}
	}
}

// asks are the exit requests that could start something at this vault. An old
// state can only be on the chain after its exit request; a wallet from before
// it said which one that is (TowerBreach.Exit) gets each state looked for.
func (v *TowerUTXOVault) asks() (ids []chainhash.Hash) {
	add := func(id string) {
		if h, err := chainhash.NewHashFromStr(id); err == nil {
			ids = append(ids, *h)
		}
	}
	seen := map[string]bool{}
	for _, g := range v.Gens {
		if !seen[g.ExitTxid] {
			seen[g.ExitTxid] = true
			add(g.ExitTxid)
		}
	}
	for _, b := range v.Breaches {
		switch {
		case b.Sent != "":
		case b.Exit == "":
			add(b.StateTxid)
		case !seen[b.Exit]:
			seen[b.Exit] = true
			add(b.Exit)
		}
	}
	return
}

// contractOf is the contract a vault is on ("": not known).
func (te *towerEVM) contractOf(v *TowerEVMVault, id *big.Int, ok bool) string {
	switch {
	case v.Contract != "":
		return v.Contract
	case ok && onOldContract(id) && te.c.sol == nil && !te.c.dollars && te.c.oldContract != "":
		return te.c.oldContract // (an old wallet, which didn't say)
	}
	return te.c.contract
}

// knows: this contract was already checked and is a vault contract (isVaults).
func (te *towerEVM) knows(addr string, pq bool) bool { return te.known[te.knownAs(addr, pq)].yes }

// window is the shortest exit window of the vaults seen here, in seconds.
func (te *towerEVM) window() int64 {
	if te.shortest == 0 {
		return 60
	}
	return te.shortest
}
