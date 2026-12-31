package talk

import (
	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// Asks are the exit requests that could start something at this vault. An old
// state can only be on the chain after its exit request; a wallet from before
// it said which one that is (TowerBreach.Exit) gets each state looked for.
func (v *TowerUTXOVault) Asks() (ids []chainhash.Hash) {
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

// TowerGen is one generation of a Bitcoin/Litecoin vault (one exit request).
type TowerGen struct {
	ExitTxid    string    // the generation's exit request
	LatestIndex int       // the newest state of this generation
	Latest      string    // the user's copy of that state signed by both (hex); "" if it doesn't pay the user more than their deposit
	Agreed      int       `json:",omitempty"` // the states the wallet has agreed to, counted from 0: the newest one's number plus 1. A state it was only offered isn't one yet (0: a wallet that doesn't say)
	Marks       [2][]byte // the wallet's own marks on its newest state and on Agreed: so it recognises what it said itself (TowerMarks)
	Sent        string    `json:",omitempty"` // the watchtower's own note: what it published
}

// TowerBreach is one revoked state and the penalty sweep for it.
type TowerBreach struct {
	Index     int
	StateTxid string // the exchange's copy of the revoked state
	Sweep     string // takes the exchange's share with its revocation secret and pays the user (hex, signed)
	Exit      string `json:",omitempty"` // the exit request the state follows: until that's on the chain, the state can't be
	Sent      string `json:",omitempty"` // the watchtower's own note: the sweep it sent
}

type TowerUTXOVault struct {
	Chain, VaultID string
	Gens           []*TowerGen
	Breaches       []*TowerBreach
	Done           bool // settled, claimed or swept: nothing left to watch
}

type TowerEVMVault struct {
	Chain, VaultID, Contract string
	PQ                       bool `json:",omitempty"` // on CastleVaultPQ: the signatures are one-time hash-based ones (wallet/eth_quantum.go)
	Index                    int
	UserSats                 int64
	Least                    int64 // the least any state so far gives the user (EthChainVault.needs)
	UserSig, ExchSig         []byte
	Done                     bool
	Pend                     string `json:",omitempty"` // the watchtower's submission waiting for a block
	Note                     string `json:",omitempty"` // its last problem, so it's only reported once

	Seen, Exiting bool `json:"-"` // its contract was checked and it was looked at; an exit is under way (nodes/look_ahead.go)
}

// TowerUpdate is everything a wallet's watchtower needs. The first update
// registers the wallet with its token; later ones must bring the same token.
type TowerUpdate struct {
	Wallet, Token, Name string
	UTXO                []*TowerUTXOVault
	EVM                 []*TowerEVMVault
	Print               string `json:",omitempty"` // stands for all of it (towerMark)
}

type TowerAuth struct{ Wallet, Token string }

type TowerStatus struct {
	Vaults    int           // vaults it is watching for this wallet
	Ready     int           // transactions and states it holds ready to send
	LastCheck int64         // unix time of its last look at the chains (0: not yet)
	Chains    []string      // the chains it watches
	FeeAddr   string        // its fee address on the EVM chains
	SolAddr   string        `json:",omitempty"` // and on Solana
	FeeLow    []string      // EVM chains where it has too little for fees
	Events    []string      // what it did for this wallet, newest last
	Newest    []TowerNewest `json:",omitempty"` // the Bitcoin and Litecoin states it has (wallet/catchup.go)
	Print     string        `json:",omitempty"` // the last update's: another one says that it was put back from an older copy
}

// TowerNewest is the newest state the watchtower has of one vault output.
type TowerNewest struct {
	Exit   string // the exit request it follows
	Index  int
	State  string // the transaction it would publish ("" if the state doesn't pay the user more than the deposit)
	Agreed int    `json:",omitempty"` // (TowerGen)
	Marks  [2][]byte
}
