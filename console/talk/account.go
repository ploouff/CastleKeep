package talk

import (
	"sync"

	"castlekeep-console/basics"
)

const TestCashCents = 1_000_000 // the "Add $10,000 test cash" button

type Account struct {
	mu        sync.Mutex
	cashCents int64
}

func NewAccount() *Account { return &Account{} }

func (a *Account) Cash() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cashCents
}

func (a *Account) Add(cents int64) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cashCents += cents
	return a.cashCents
}

// Spend takes cents from the balance, or refuses without changing it.
func (a *Account) Spend(cents int64) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if cents > a.cashCents {
		return a.cashCents, basics.UserErr("That costs %s and you have %s in cash.", basics.FmtUSD(cents), basics.FmtUSD(a.cashCents))
	}
	a.cashCents -= cents
	return a.cashCents, nil
}

func (a *Account) Set(cents int64) {
	a.mu.Lock()
	a.cashCents = cents
	a.mu.Unlock()
}

type Holding struct {
	Chain      string `json:"chain"`
	Name       string `json:"name"`
	Ticker     string `json:"ticker"`
	Ready      bool   `json:"ready"`
	Price      int64  `json:"price"`              // millionths of a dollar per coin (basics/price.go)
	WalletSats int64  `json:"walletSats"`         // confirmed plus pending
	VaultSats  int64  `json:"vaultSats"`          // your share of the latest state, while the vault is open
	ElseSats   int64  `json:"elseSats,omitempty"` // your share of vaults at other exchanges (wallet/exchanges.go)
	ValueCents int64  `json:"valueCents"`
}

type AccountView struct {
	CashCents  int64           `json:"cashCents"`
	Holdings   []Holding       `json:"holdings"`
	TotalCents int64           `json:"totalCents"`
	Elsewhere  []ElsewhereView `json:"elsewhere,omitempty"` // at other exchanges (wallet/exchanges.go); in the total
	Old        bool            `json:"-"`                   // a network's node isn't answering, so some amounts are older or missing
}

func ShowAccount(a *Account, engines []Engine) AccountView {
	out := AccountView{CashCents: a.Cash()}
	out.TotalCents = out.CashCents
	var wg sync.WaitGroup
	for _, e := range engines {
		if e, ok := e.(interface{ Warm() }); ok { // public networks: ask them all at once
			wg.Add(1)
			go func() { defer wg.Done(); e.Warm() }()
		}
	}
	wg.Wait()
	for _, e := range engines {
		s := e.Snapshot()
		h := Holding{Chain: s.Chain.ID, Name: s.Chain.Name, Ticker: s.Chain.Ticker, Ready: s.Ready, Price: s.Price}
		if s.Ready {
			h.WalletSats = s.WalletSats + s.WalletPend
			if v := s.Vault; v != nil && v.Status != "closed" && v.Status != "closing" {
				h.VaultSats = v.UserSats
			}
			h.ValueCents = basics.OrderCost(h.WalletSats+h.VaultSats, s.Price)
		}
		out.Old = out.Old || s.NodeDown != ""
		out.TotalCents += h.ValueCents
		out.Holdings = append(out.Holdings, h)
	}
	return out
}
