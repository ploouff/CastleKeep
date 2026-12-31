package wallet

// A wallet's vaults, the way the code that trades sees them: the same on every
// network. What a network does its own way (secrets on Bitcoin and Litecoin,
// one signature each on the EVM chains and Solana) is behind heldVault, in
// wallet/vaults_btc.go and wallet/vaults_evm.go. Trading itself is in
// wallet/trade.go, once. The exchange's side is exchange/vaults.go.
//
// Test networks only. Not audited.

import (
	"fmt"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// heldBase is what the wallet keeps about a vault on any network.
type heldBase struct {
	Looks            // is the newest state in the file the newest there is? (wallet/catchup.go)
	ExchFault string // set when the exchange broke the protocol
	Offered   bool   // the exchange may hold an offer the wallet won't finish, to drop before the next request
	Settling  bool   // both sides signed to settle it: it can't trade any more, even if that didn't go through (errSettling); saved
	Closed    string // how it closed; "": it's open
	CloseSure bool   // a block has what closed it (until then something else may)
	told      string // what the lookout said last (wallet/lookout.go); saved
	Events    []string
}

func (b *heldBase) held() *heldBase        { return b }
func (b *heldBase) log(f string, a ...any) { b.Events = append(b.Events, fmt.Sprintf(f, a...)) }

// heldVault is one of the wallet's vaults. (w.mu held for all of it.)
type heldVault interface {
	held() *heldBase
	chain() string
	vid() string
	now() rules.Split             // the newest state; number -1: there's none yet
	yours() (sats int64, ok bool) // the user's side now, also before there's a state
	ready() error                 // why there's nothing to sign yet
	exitAsked() bool              // this wallet asked for an exit
	Stuck() bool                  // it can only be settled (settleOnly)
	busy() bool                   // something here needs the wallet to stay open (wallet/rest.go)

	// waits: what was signed and sent without an answer so far ("": nothing),
	// its trade's note, if it's a trade, and why there's no answer.
	waits() (what string, note *TradeNote, why string)

	// a trade, step by step
	NextHash() ([]byte, error)                                                              // drops an offer that's left, then: what to ask with
	ask(side string, sats int64, hash []byte, rate int64) (talk.SwapOfferLeg, int64, error) // for an offer, and its price
	has(off talk.SwapOfferLeg) bool                                                         // the offer is for this kind of vault
	sign(off talk.SwapOfferLeg, want rules.Split, note TradeNote) (undo func(), err error)  // checks it, signs, and notes that it waits for an answer
	commit() error                                                                          // sends what was signed (again), and checks the answer
	finish() error                                                                          // commit, and whatever else is unfinished
	drop() error                                                                            // gives an offer up that wasn't signed

	// after opening an older file (wallet/catchup.go, exchange/put_back.go)
	known() bool // it's certain enough which vault this is to ask about it
	catchUp() error
	letGo() error
	lookUp(have int) (talk.LookResp, error)
	showReq(from int) talk.ShowReq

	settle() error
	exit() error
	claim() error
	capacity(sats int64) error
}

// here is the open vault for a coin at this exchange.
func (w *Wallet) here(chain string) (heldVault, error) {
	if nodes.IsEVM(chain) || chain == "" {
		we, v, err := w.ethVault(chain)
		if err != nil {
			return nil, err
		}
		return EVMHeld{w, we, v}, nil
	}
	wc, v, err := w.openVault(chain)
	if err != nil {
		return nil, err
	}
	return BTCHeld{w, wc, v}, nil
}

// vaultsHere are the newest vault of every coin at this exchange, open or not.
func (w *Wallet) vaultsHere() (out []heldVault) {
	for _, id := range basics.SortedKeys(w.Chains) {
		if wc := w.Chains[id]; wc.Vault != nil {
			out = append(out, BTCHeld{w, wc, wc.Vault})
		}
	}
	for _, id := range basics.SortedKeys(w.EVM) {
		if we := w.EVM[id]; we.Vault != nil {
			out = append(out, EVMHeld{w, we, we.Vault})
		}
	}
	return
}

func (w *Wallet) VaultID(chain string) (string, error) {
	v, err := w.here(chain)
	if err != nil {
		return "", err
	}
	return v.vid(), nil
}

// noVault: there has never been a vault for this coin here. (w.mu held.)
func (w *Wallet) noVault(chain string) bool {
	for _, v := range w.vaultsHere() {
		if v.chain() == chain {
			return false
		}
	}
	return true
}

// InVaults is the wallet's side of its open vaults at this exchange (w.mu held).
func (w *Wallet) InVaults() map[string]int64 {
	out := map[string]int64{}
	for _, v := range w.vaultsHere() {
		if v.held().Closed == "" {
			if sats, ok := v.yours(); ok {
				out[v.chain()] = sats
			}
		}
	}
	return out
}

// with does something to a coin's open vault.
func (w *Wallet) with(chain string, do func(heldVault) error) error {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	v, err := w.here(chain)
	if err != nil {
		return err
	}
	return do(v)
}

// Settle closes the vault at its newest split, both sides signing.
func (w *Wallet) Settle(chain string) error { return w.with(chain, heldVault.settle) }

// Exit starts the exit window, without the exchange.
func (w *Wallet) Exit(chain string) error { return w.with(chain, heldVault.exit) }

// Claim ends it, once the window is over.
func (w *Wallet) Claim(chain string) error { return w.with(chain, heldVault.claim) }

// Capacity asks the exchange to add coins of its own to the vault.
func (w *Wallet) Capacity(chain string, sats int64) error {
	return w.with(chain, func(v heldVault) error { return v.capacity(sats) })
}
