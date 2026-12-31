package exchange

import (
	"bytes"
	"sync"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

const pqMaxBooks = 3 // books the exchange keeps per account for vaults not opened yet

// Cv is the contract a vault lives on.
func (xe *XEth) Cv(v *XEthVault) *nodes.EthEngine {
	if v.PQ != nil {
		return xe.Q.At(v.ID)
	}
	return xe.C.At(v.ID)
}

func (x *Exchange) SaveNow() error {
	x.Save()
	if x.File != "" && x.SaveErr != "" {
		return basics.UserErr("The exchange couldn't save its file, so it signed nothing.")
	}
	return nil
}

var bookMaker sync.Mutex

// ethBook makes a fresh book of one-time keys for a vault the account is
// about to open, and gives its key.
func (x *Exchange) ethBook(r talk.EthBookReq) (talk.EthBookResp, error) {
	x.Mu.Lock()
	xe, err := x.evmc(r.Chain)
	if err == nil && xe.Q.Contract == "" {
		err = basics.UserErr("The exchange has no quantum-resistant contract on %s yet.", nodes.EVMName(xe.ID))
	}
	if err == nil && xe.Mode == "offline" {
		err = basics.UserErr("The exchange is offline.")
	}
	if err == nil && x.guard != nil && !x.guard.Books.Allow(r.Account) {
		err = basics.LimitErr("Too many new quantum-resistant vaults from your wallet. Wait a minute and try again.")
	}
	x.Mu.Unlock()
	if err != nil {
		return talk.EthBookResp{}, err
	}
	b := rules.NewPQBook()
	bookMaker.Lock() // one at a time, so they never take more than one of the computer's processors
	key := b.Key()   // about a million hashes: done without holding x.mu
	bookMaker.Unlock()
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if xe.PQPending == nil {
		xe.PQPending = map[string][]*rules.PQBook{}
	}
	books := append(xe.PQPending[r.Account], b)
	if len(books) > pqMaxBooks {
		books = books[len(books)-pqMaxBooks:]
	}
	xe.PQPending[r.Account] = books
	if err := x.SaveNow(); err != nil {
		return talk.EthBookResp{}, err
	}
	return talk.EthBookResp{Key: key, Contract: xe.Q.Contract}, nil
}

// pqTake finds the account's waiting book with this key and hands it over.
func (xe *XEth) pqTake(account string, key []byte) *rules.PQBook {
	books := xe.PQPending[account]
	for i, b := range books {
		if bytes.Equal(b.Key(), key) {
			xe.PQPending[account] = append(books[:i:i], books[i+1:]...)
			return b
		}
	}
	return nil
}

func (x *Exchange) ethPages(r talk.EthPagesReq) (talk.EthPagesResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	_, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return talk.EthPagesResp{}, err
	}
	if v.PQ == nil || v.Account != r.Account {
		return talk.EthPagesResp{}, basics.UserErr("That isn't one of your quantum-resistant vaults.")
	}
	return talk.EthPagesResp{UserMax: v.PQ.TheirMax}, nil
}

// signs is a vault as the exchange signs for it (rules/evm.go).
func (xe *XEth) signs(v *XEthVault) rules.EthSigns {
	return rules.EthSigns{C: xe.Cv(v), ID: v.ID, Mine: xe.Addr, Theirs: v.User, PQ: v.PQ, Once: true}
}

// ethSign signs a split of a vault for the exchange, to be a state or to settle at once.
func (x *Exchange) ethSign(xe *XEth, v *XEthVault, what string, s rules.Split) ([]byte, error) {
	return xe.signs(v).Sign(xe.key, what, s, x.SaveNow, "The exchange has used all its one-time keys for this vault. Settle it or request an exit, then open a new one.")
}
