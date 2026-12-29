package main

// Looking out for a vault while the wallet is closed (browser extension), and
// saying so when somebody else closes one.
//
// The extension's small background part (web/extension-button.js) can't run the
// wallet: it has no keys, and a wallet with a PIN can't be opened without it.
// But anyone may ask a node whether an exit has begun. So the wallet leaves it
// the questions (Lookout), ready made: which node, what to ask, and how an exit
// shows in the answer. They say which vaults there are, and nothing about what's
// in them. When one says yes, the wallet is started in a hidden page and does
// what it always does.
//
// With a PIN its owner is told to unlock it. Until then the extension can at
// least punish an old Bitcoin or Litecoin balance: for that the wallet leaves it
// the payments that take the exchange's share, already signed (OldBalance). They
// only work once the exchange cheats, and pay nobody but the user.
//
// The watchtowers do the same without the browser. This is for when they're the
// ones that can't be trusted, or aren't running.
//
// Test networks only. Not audited.

import (
	"encoding/json"
	"fmt"
	"sort"
)

// Probe is a question about one vault for a chain's node.
type Probe struct {
	Key         string // which vault
	Chain, Name string // "btc", "Bitcoin"
	URL         string `json:",omitempty"` // the node
	Ask         string `json:",omitempty"` // the request (JSON-RPC)
	// How an exit shows in the answer: "tx", there's a result; "word", the
	// 32-byte word number At of a contract's answer isn't zero; "bytes", the
	// eight bytes from At in the account's data aren't.
	Kind string `json:",omitempty"`
	At   int    `json:",omitempty"`
	// The vault is being left: nothing to ask, but the wallet has to look in
	// now and then until its share is in.
	Going bool         `json:",omitempty"`
	Old   []OldBalance `json:",omitempty"` // with a PIN
}

// OldBalance is one the exchange must not use any more: its transaction, and
// the payment that takes the exchange's share for it.
type OldBalance struct{ Txid, Sweep string }

// oldMost is how many of them the extension keeps for a vault output: those
// that give the user the least.
const oldMost = 200

func (v *wVault) oldBalances(gen int) (list []OldBalance) {
	var old []*pstate
	for _, s := range v.states {
		if s.Gen == gen && s.revoked && s.rSecret != nil && s.rIdx >= 0 {
			old = append(old, s)
		}
	}
	sort.SliceStable(old, func(i, j int) bool { return old[i].UserSats < old[j].UserSats })
	for _, s := range old[:min(len(old), oldMost)] {
		list = append(list, OldBalance{s.etx.TxHash().String(), txHex(v.penaltySweep(s))})
	}
	return list
}

func nodeAsk(version, method string, params ...any) string {
	b, _ := json.Marshal(map[string]any{"jsonrpc": version, "id": 1, "method": method, "params": params})
	return string(b)
}

// Lookout is what to look out for, at every exchange.
func (w *Wallet) Lookout() []Probe {
	w.mu.Lock()
	defer w.mu.Unlock()
	out, pin := []Probe{}, false
	if k := w.first().seal; k != nil {
		pin = k.pin != nil
	}
	for _, e := range w.allHeld() {
		for _, id := range sortedKeys(e.chains) {
			wc := e.chains[id]
			name := wc.cfg.Info.Name
			for _, v := range wc.vaults() {
				p := Probe{Key: id + "/" + v.id, Chain: id, Name: name}
				if len(v.states) == 0 || v.over() {
					continue
				}
				// (A settlement that waits for a block isn't one: an exit can still come before it.)
				p.Going = v.closed != "" && v.closed != "settled" || v.exitSent || v.exitSeen
				if p.Going && !pin {
					out = append(out, p)
					continue
				}
				// (Of the outputs the vault had before the last deposit into it,
				// only the one before can still be left.)
				for i := max(0, len(v.gens)-2); i < len(v.gens); i++ {
					p.URL, p.Kind = wc.c.rpc.url, "tx"
					p.Ask = nodeAsk("1.0", "getrawtransaction", v.gens[i].exitTx.TxHash().String(), 1)
					if pin {
						p.Old = v.oldBalances(i)
					}
					out = append(out, p)
				}
			}
		}
		for _, id := range sortedKeys(e.evm) {
			we := e.evm[id]
			v := we.vault
			if v == nil || v.id == nil || v.closeSure || len(v.states) == 0 {
				continue
			}
			p := Probe{Key: id + "/" + v.key(), Chain: id, Name: evmName(netOf(id))}
			c := we.cv(v)
			switch {
			case v.exitTx != "" || v.told != "":
				p.Going = true
			case c.sol != nil:
				at, _ := solVaultOf(v.id)
				p.URL, p.Kind, p.At = c.sol.node.url, "bytes", solExitAt
				p.Ask = nodeAsk("2.0", "getAccountInfo", at.String(), map[string]string{"commitment": c.sol.node.level(), "encoding": "base64"})
			default:
				p.URL, p.Kind, p.At = c.url, "word", 6 // exitStart (readVaultAt)
				p.Ask = nodeAsk("2.0", "eth_call", map[string]string{"to": c.contract, "data": vaultRead(v.id)}, "latest")
			}
			out = append(out, p)
		}
	}
	return out
}

// solExitAt is where ExitStart is in a Solana vault's account (parseSolVault).
const solExitAt = 72 + 8*6

// ------------------------------------------------------------------ messages

// vaultNews tells the user, once, when an exit is under way that this wallet
// didn't ask for, and how it went. v.told is saved: what was said last.
// (w.mu held.)
func (w *Wallet) vaultNews(wc *wChain, v *wVault) {
	name, t := wc.cfg.Info.Name, wc.cfg.Info.Ticker
	s := v.published
	switch {
	case v.sweepKind == "penalty" && v.told != "old" && s != nil:
		v.told = "old"
		w.notify(wc.id, fmt.Sprintf("The exchange closed your %s vault with an old balance. For that, its share of it is yours too: %s.", name, fmtCoin(v.penaltySweep(s).TxOut[0].Value, t)))
	case v.sweepKind == "user" && v.told != "done" && s != nil:
		v.told = "done"
		w.notify(wc.id, fmt.Sprintf("Your %s vault is closed, and your share is on its way to your wallet: %s.", name, fmtCoin(v.ownSweep(s).TxOut[0].Value, t)))
	case v.over() && v.told == "exit":
		v.told = "done"
		w.notify(wc.id, fmt.Sprintf("Your %s vault is closed, and your share is in your wallet.", name))
	case v.exitSeen && !v.exitSent && !v.settling && v.told == "":
		v.told = "exit"
		w.notify(wc.id, exitElsewhere(name+" vault"))
	}
}

func exitElsewhere(vault string) string {
	return fmt.Sprintf("Your %s is being closed: there's an exit request that this wallet didn't send. Your wallet makes sure that your newest balance counts.", vault)
}

// ethVaultNews is the same for an EVM or Solana vault. (w.mu held.)
func (w *Wallet) ethVaultNews(we *wEth, v *wEthVault, cv ethChainVault) {
	name := evmName(netOf(we.id)) + " vault"
	if isUSD(we.id) {
		name = "dollar vault on " + evmName(netOf(we.id))
	}
	switch {
	case cv.closed && v.told == "exit":
		v.told = "done"
		w.notify(we.id, fmt.Sprintf("Your %s is closed, and your share is in your wallet.", name))
	case !cv.closed && cv.exitStart != 0 && v.exitTx == "" && v.told == "":
		v.told = "exit"
		w.notify(we.id, exitElsewhere(name))
	}
}
