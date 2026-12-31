package wallet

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

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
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

func (v *WVault) oldBalances(gen int) (list []OldBalance) {
	var old []*rules.Pstate
	for _, s := range v.States {
		if s.Gen == gen && s.Revoked && s.RSecret != nil && s.RIdx >= 0 {
			old = append(old, s)
		}
	}
	sort.SliceStable(old, func(i, j int) bool { return old[i].UserSats < old[j].UserSats })
	for _, s := range old[:min(len(old), oldMost)] {
		list = append(list, OldBalance{s.Etx.TxHash().String(), nodes.TxHex(v.PenaltySweep(s))})
	}
	return list
}

func nodeAsk(version, method string, params ...any) string {
	b, _ := json.Marshal(map[string]any{"jsonrpc": version, "id": 1, "method": method, "params": params})
	return string(b)
}

// Lookout is what to look out for, at every exchange.
func (w *Wallet) Lookout() []Probe {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	out, pin := []Probe{}, false
	if k := w.First().Seal; k != nil {
		pin = k.Pin != nil
	}
	for _, e := range w.allHeld() {
		for _, id := range basics.SortedKeys(e.Chains) {
			wc := e.Chains[id]
			name := wc.Cfg.Info.Name
			for _, v := range wc.Vaults() {
				p := Probe{Key: id + "/" + v.ID, Chain: id, Name: name}
				if len(v.States) == 0 || v.over() {
					continue
				}
				// (A settlement that waits for a block isn't one: an exit can still come before it.)
				p.Going = v.Closed != "" && v.Closed != "settled" || v.ExitSent || v.exitSeen
				if p.Going && !pin {
					out = append(out, p)
					continue
				}
				// (Of the outputs the vault had before the last deposit into it,
				// only the one before can still be left.)
				for i := max(0, len(v.Gens)-2); i < len(v.Gens); i++ {
					p.URL, p.Kind = wc.C.RPC.URL, "tx"
					p.Ask = nodeAsk("1.0", "getrawtransaction", v.Gens[i].ExitTx.TxHash().String(), 1)
					if pin {
						p.Old = v.oldBalances(i)
					}
					out = append(out, p)
				}
			}
		}
		for _, id := range basics.SortedKeys(e.EVM) {
			we := e.EVM[id]
			v := we.Vault
			if v == nil || v.ID == nil || v.CloseSure || len(v.States) == 0 {
				continue
			}
			p := Probe{Key: id + "/" + v.Key(), Chain: id, Name: nodes.EVMName(basics.NetOf(id))}
			c := we.Cv(v)
			switch {
			case v.ExitTx != "" || v.told != "":
				p.Going = true
			case c.Sol != nil:
				at, _ := nodes.SolVaultOf(v.ID)
				p.URL, p.Kind, p.At = c.Sol.Node.URL, "bytes", solExitAt
				p.Ask = nodeAsk("2.0", "getAccountInfo", at.String(), map[string]string{"commitment": c.Sol.Node.Level(), "encoding": "base64"})
			default:
				p.URL, p.Kind, p.At = c.URL, "word", 6 // exitStart (readVaultAt)
				p.Ask = nodeAsk("2.0", "eth_call", map[string]string{"to": c.Contract, "data": nodes.VaultRead(v.ID)}, "latest")
			}
			out = append(out, p)
		}
	}
	return out
}

// solExitAt is where ExitStart is in a Solana vault's account (ParseSolVault).
const solExitAt = 72 + 8*6

// ------------------------------------------------------------------ messages

// vaultNews tells the user, once, when an exit is under way that this wallet
// didn't ask for, and how it went. v.told is saved: what was said last.
// (w.mu held.)
func (w *Wallet) vaultNews(wc *wChain, v *WVault) {
	name, t := wc.Cfg.Info.Name, wc.Cfg.Info.Ticker
	s := v.Published
	switch {
	case v.SweepKind == "penalty" && v.told != "old" && s != nil:
		v.told = "old"
		w.notify(wc.ID, fmt.Sprintf("The exchange closed your %s vault with an old balance. For that, its share of it is yours too: %s.", name, basics.FmtCoin(v.PenaltySweep(s).TxOut[0].Value, t)))
	case v.SweepKind == "user" && v.told != "done" && s != nil:
		v.told = "done"
		w.notify(wc.ID, fmt.Sprintf("Your %s vault is closed, and your share is on its way to your wallet: %s.", name, basics.FmtCoin(v.ownSweep(s).TxOut[0].Value, t)))
	case v.over() && v.told == "exit":
		v.told = "done"
		w.notify(wc.ID, fmt.Sprintf("Your %s vault is closed, and your share is in your wallet.", name))
	case v.exitSeen && !v.ExitSent && !v.Settling && v.told == "":
		v.told = "exit"
		w.notify(wc.ID, exitElsewhere(name+" vault"))
	}
}

func exitElsewhere(vault string) string {
	return fmt.Sprintf("Your %s is being closed: there's an exit request that this wallet didn't send. Your wallet makes sure that your newest balance counts.", vault)
}

// ethVaultNews is the same for an EVM or Solana vault. (w.mu held.)
func (w *Wallet) ethVaultNews(we *WEth, v *WEthVault, cv nodes.EthChainVault) {
	name := nodes.EVMName(basics.NetOf(we.id)) + " vault"
	if basics.IsUSD(we.id) {
		name = "dollar vault on " + nodes.EVMName(basics.NetOf(we.id))
	}
	switch {
	case cv.Closed && v.told == "exit":
		v.told = "done"
		w.notify(we.id, fmt.Sprintf("Your %s is closed, and your share is in your wallet.", name))
	case !cv.Closed && cv.ExitStart != 0 && v.ExitTx == "" && v.told == "":
		v.told = "exit"
		w.notify(we.id, exitElsewhere(name))
	}
}
