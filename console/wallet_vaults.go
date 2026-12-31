package main

// A wallet's vaults, the way the code that trades sees them: the same on every
// network. What a network does its own way (secrets on Bitcoin and Litecoin,
// one signature each on the EVM chains and Solana) is behind heldVault, in
// wallet_vaults_btc.go and wallet_vaults_evm.go. Trading itself is in
// wallet_trade.go, once. The exchange's side is exchange_vaults.go.
//
// Test networks only. Not audited.

import "fmt"

// heldBase is what the wallet keeps about a vault on any network.
type heldBase struct {
	looks            // is the newest state in the file the newest there is? (wallet_catchup.go)
	exchFault string // set when the exchange broke the protocol
	offered   bool   // the exchange may hold an offer the wallet won't finish, to drop before the next request
	settling  bool   // both sides signed to settle it: it can't trade any more, even if that didn't go through (errSettling); saved
	closed    string // how it closed; "": it's open
	closeSure bool   // a block has what closed it (until then something else may)
	told      string // what the lookout said last (wallet_lookout.go); saved
	Events    []string
}

func (b *heldBase) held() *heldBase        { return b }
func (b *heldBase) log(f string, a ...any) { b.Events = append(b.Events, fmt.Sprintf(f, a...)) }

// heldVault is one of the wallet's vaults. (w.mu held for all of it.)
type heldVault interface {
	held() *heldBase
	chain() string
	vid() string
	now() split                   // the newest state; number -1: there's none yet
	yours() (sats int64, ok bool) // the user's side now, also before there's a state
	ready() error                 // why there's nothing to sign yet
	exitAsked() bool              // this wallet asked for an exit
	stuck() bool                  // it can only be settled (settleOnly)
	busy() bool                   // something here needs the wallet to stay open (wallet_rest.go)

	// waits: what was signed and sent without an answer so far ("": nothing),
	// its trade's note, if it's a trade, and why there's no answer.
	waits() (what string, note *tradeNote, why string)

	// a trade, step by step
	nextHash() ([]byte, error)                                                         // drops an offer that's left, then: what to ask with
	ask(side string, sats int64, hash []byte, rate int64) (SwapOfferLeg, int64, error) // for an offer, and its price
	has(off SwapOfferLeg) bool                                                         // the offer is for this kind of vault
	sign(off SwapOfferLeg, want split, note tradeNote) (undo func(), err error)        // checks it, signs, and notes that it waits for an answer
	commit() error                                                                     // sends what was signed (again), and checks the answer
	finish() error                                                                     // commit, and whatever else is unfinished
	drop() error                                                                       // gives an offer up that wasn't signed

	// after opening an older file (wallet_catchup.go, app_put_back.go)
	known() bool // it's certain enough which vault this is to ask about it
	catchUp() error
	letGo() error
	lookUp(have int) (LookResp, error)
	showReq(from int) ShowReq

	settle() error
	exit() error
	claim() error
	capacity(sats int64) error
}

// here is the open vault for a coin at this exchange.
func (w *Wallet) here(chain string) (heldVault, error) {
	if isEVM(chain) || chain == "" {
		we, v, err := w.ethVault(chain)
		if err != nil {
			return nil, err
		}
		return evmHeld{w, we, v}, nil
	}
	wc, v, err := w.openVault(chain)
	if err != nil {
		return nil, err
	}
	return btcHeld{w, wc, v}, nil
}

// vaultsHere are the newest vault of every coin at this exchange, open or not.
func (w *Wallet) vaultsHere() (out []heldVault) {
	for _, id := range sortedKeys(w.chains) {
		if wc := w.chains[id]; wc.vault != nil {
			out = append(out, btcHeld{w, wc, wc.vault})
		}
	}
	for _, id := range sortedKeys(w.evm) {
		if we := w.evm[id]; we.vault != nil {
			out = append(out, evmHeld{w, we, we.vault})
		}
	}
	return
}

func (w *Wallet) vaultID(chain string) (string, error) {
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

// inVaults is the wallet's side of its open vaults at this exchange (w.mu held).
func (w *Wallet) inVaults() map[string]int64 {
	out := map[string]int64{}
	for _, v := range w.vaultsHere() {
		if v.held().closed == "" {
			if sats, ok := v.yours(); ok {
				out[v.chain()] = sats
			}
		}
	}
	return out
}

// with does something to a coin's open vault.
func (w *Wallet) with(chain string, do func(heldVault) error) error {
	w.mu.Lock()
	defer w.mu.Unlock()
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
