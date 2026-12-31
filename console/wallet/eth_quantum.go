package wallet

// The quantum-resistant vault (contract/CastleVaultPQ.sol) in the separate
// exchange and wallet programs. Messages and steps are the ones in
// wallet/eth.go; what changes is how each side signs and checks:
//
//   - each side has a book of 1,024 one-time keys per vault (rules/quantum_keys.go). The
//     contract records both books' keys when the vault opens, so before
//     locking, the wallet asks the exchange for a fresh book's key
//     (/v1/eth/pq/book). The exchange only registers a vault that records
//     one of its own books made for that account.
//   - every signature uses the next unused page, which is recorded as used
//     in the saved file before the signature leaves the program; a page is
//     never used for a second message, even if a trade is abandoned.
//   - the exit request is signed too, always with the book's last page: it is
//     the same message every time, so signing it again gives the same
//     signature and needs nothing from the exchange.
//   - after loading its file (a restart, or a restored backup that may be
//     behind) the wallet asks the exchange for the highest page of its own
//     it has seen (/v1/eth/pq/pages) and carries on after it.
//
// Limits: only the coins inside the vault are protected this way. The
// wallet's address, gas and payouts stay ordinary ECDSA. Test networks only.
// Not audited.

import (
	"bytes"
	"fmt"
	"math/big"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// pqPagesText is what the page shows about a book.
func pqPagesText(b *rules.PQBook) string {
	return fmt.Sprintf("%d of %d one-time keys used", b.Next, rules.PQExitPage)
}

// ------------------------------------------------------------------ wallet side

func (we *WEth) Cv(v *WEthVault) *nodes.EthEngine {
	if v.PQ != nil {
		return we.Q.At(v.ID)
	}
	return we.C.At(v.ID)
}

// Key is the vault's name in messages to the exchange.
func (v *WEthVault) Key() string { return rules.EthVaultKey(v.PQ != nil, v.ID) }

// pqReady says whether this wallet can open a quantum-resistant vault here.
func (we *WEth) pqReady() bool {
	return we.Q.Contract != "" && (!we.C.Public || we.QChecked)
}

func (w *Wallet) SaveNow() error {
	w.Keep()
	if f := w.First(); f.File != "" && f.SaveErr != "" {
		return basics.UserErr("Couldn't save your wallet file, so nothing was signed: %s", f.SaveErr)
	}
	return nil
}

// pqSync: after loading, ask the exchange for the highest page of ours it
// has seen, and carry on after it (and after any in our own states).
func (w *Wallet) pqSync(we *WEth, v *WEthVault) error {
	if v.PQ.Synced {
		return nil
	}
	var r talk.EthPagesResp
	if err := w.Call("/v1/eth/pq/pages", talk.EthPagesReq{Account: w.Account, Chain: we.id, VaultID: v.Key()}, &r); err != nil {
		return basics.UserErr("Couldn't ask the exchange which of your one-time keys it has seen, so nothing was signed: %v", err)
	}
	next := r.UserMax + 1
	for _, s := range v.States {
		if p := rules.PQPage(s.UserSig); p >= next && p < rules.PQExitPage {
			next = p + 1
		}
	}
	if b := v.PQ.Book; next > b.Next {
		v.log("Skipped one-time keys %d to %d: the exchange has seen them (this file was behind)", b.Next, next-1)
		b.Next = next
	}
	v.PQ.Synced = true
	return w.SaveNow()
}

// signs is a vault as the wallet signs for it (rules/evm.go).
func (we *WEth) signs(v *WEthVault) rules.EthSigns {
	return rules.EthSigns{C: we.Cv(v), ID: v.ID, Mine: we.Addr, Theirs: we.exchAddr, PQ: v.PQ}
}

// EthSign signs a split of our vault, to be a state or to settle at once.
func (w *Wallet) EthSign(we *WEth, v *WEthVault, what string, s rules.Split) ([]byte, error) {
	if v.PQ != nil {
		if err := w.pqSync(we, v); err != nil {
			return nil, err
		}
	}
	return we.signs(v).Sign(we.Key, what, s, w.SaveNow, "All of this vault's one-time keys are used. Request an exit to get your coins out.")
}

// pqExit is the calldata for our exit request: the exit message signed with
// the book's last page.
func (we *WEth) pqExit(v *WEthVault) string {
	return nodes.PQExitCall(v.ID, false, v.PQ.Book.SignPage(rules.PQExitPage, we.Cv(v).ExitMessage(v.ID)))
}

// pqFind looks for our vault on the contract by its keys, when the open
// transaction's hash wasn't saved (the program stopped while sending it).
func (we *WEth) pqFind(v *WEthVault) *big.Int {
	b, err := we.Cv(v).EthCall(nodes.Calldata("nextId()"))
	if err != nil || len(b) < 32 {
		return nil
	}
	mine, end := v.PQ.Book.Key(), new(big.Int).SetBytes(b[:32])
	for i := int64(0); i < 64; i++ {
		id := new(big.Int).Add(v.ID, big.NewInt(i))
		if id.Cmp(end) >= 0 {
			break
		}
		if uk, ek, err := we.Q.At(id).ReadKeys(id); err == nil && bytes.Equal(uk, mine) && bytes.Equal(ek, v.PQ.TheirKey) {
			return id
		}
	}
	return nil
}
