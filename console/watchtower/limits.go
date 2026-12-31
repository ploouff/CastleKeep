package watchtower

import (
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// SetLimits changes a shared watchtower's limits (Shared sets DefaultLimits).
func (t *Tower) SetLimits(l door.Limits) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	t.guard = door.NewGuard(l)
}

func (t *Tower) limits() *door.Guard {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	if !t.IsShared {
		return nil
	}
	return t.guard
}

// TowerRoom checks an update fits in what the watchtower keeps for one
// wallet. tw is nil for a wallet signing up. (t.mu held.)
func (t *Tower) TowerRoom(tw *TowerWallet, u talk.TowerUpdate) error {
	g := t.guard
	if !t.IsShared || g == nil {
		return nil
	}
	if tw == nil {
		tw = &TowerWallet{}
	}
	vaults, bytes := towerGrowth(tw, u)
	if g.TowerVaults > 0 && len(tw.UTXO)+len(tw.EVM)+vaults > g.TowerVaults {
		return basics.UserErr("This watchtower watches at most %d vaults for one wallet. Ask its operator, or use another watchtower.", g.TowerVaults)
	}
	if g.TowerBytes > 0 && towerSize(tw)+bytes > g.TowerBytes {
		return basics.UserErr("This watchtower keeps at most %s of signed transactions for one wallet. Ask its operator, or use another watchtower.", basics.SizeText(g.TowerBytes))
	}
	if now := time.Now(); now.Sub(t.KeptAt) > time.Minute {
		t.kept, t.KeptAt = 0, now
		for _, tw := range t.Wallets {
			t.kept += towerSize(tw)
		}
	}
	if g.TowerAll > 0 && t.kept+bytes > g.TowerAll && towerSize(tw)+bytes > door.TowerSmall {
		return basics.UserErr("This watchtower is nearly full, so it takes no more from wallets that keep a lot there. Ask its operator, or use another watchtower.")
	}
	t.kept += bytes
	return nil
}

// backupRoom checks a new copy of a backup fits in what the watchtower keeps
// for everyone. was is the backup so far (nil: none). (t.mu held.)
func (t *Tower) backupRoom(was *BackupRec, size int) error {
	g := t.guard
	if !t.IsShared || g == nil || g.BackupAll <= 0 || size <= door.BackupSmall {
		return nil
	}
	for _, b := range t.Backups {
		size += len(b.Data) + len(b.PrevData)
	}
	if was != nil {
		size -= len(was.PrevData) // the oldest copy goes
	}
	if size > g.BackupAll {
		return basics.UserErr("The server's room for backups is nearly full, so it takes only small ones now. Ask its operator, and keep a backup file yourself.")
	}
	return nil
}

// towerEVMRecSize: a quantum-resistant vault's two signatures are about
// 2.5 KB each.
func towerEVMRecSize(v *talk.TowerEVMVault) int {
	if v.PQ {
		return door.TowerEVMSize + 2*rules.PQSigLen
	}
	return door.TowerEVMSize
}

// towerSize is roughly how much a wallet's record takes: its signed
// transactions, in hex.
func towerSize(tw *TowerWallet) int {
	n := 0
	for _, v := range tw.EVM {
		n += towerEVMRecSize(v)
	}
	for _, v := range tw.UTXO {
		for _, g := range v.Gens {
			n += len(g.ExitTxid) + len(g.Latest)
		}
		for _, b := range v.Breaches {
			n += len(b.StateTxid) + len(b.Sweep)
		}
	}
	return n
}

// towerGrowth is how many vaults and how much data an update would add to
// a wallet's record (MergeTowerUTXO and MergeTowerEVM keep only what's new).
func towerGrowth(tw *TowerWallet, u talk.TowerUpdate) (vaults, bytes int) {
	type seen struct {
		gens   map[string]int // exit txid -> size of its newest state
		states map[string]bool
	}
	utxo := map[string]*seen{}
	for _, in := range u.UTXO {
		key := in.Chain + "/" + in.VaultID
		s := utxo[key]
		if s == nil {
			s = &seen{gens: map[string]int{}, states: map[string]bool{}}
			utxo[key] = s
			if have := tw.UTXO[key]; have != nil {
				for _, g := range have.Gens {
					s.gens[g.ExitTxid] = len(g.Latest)
				}
				for _, b := range have.Breaches {
					s.states[b.StateTxid] = true
				}
			} else {
				vaults++
			}
		}
		for _, g := range in.Gens {
			if old, ok := s.gens[g.ExitTxid]; !ok {
				bytes += len(g.ExitTxid) + len(g.Latest)
				s.gens[g.ExitTxid] = len(g.Latest)
			} else if len(g.Latest) > old {
				bytes += len(g.Latest) - old
				s.gens[g.ExitTxid] = len(g.Latest)
			}
		}
		for _, b := range in.Breaches {
			if !s.states[b.StateTxid] {
				bytes += len(b.StateTxid) + len(b.Sweep)
				s.states[b.StateTxid] = true
			}
		}
	}
	evm := map[string]bool{}
	for _, in := range u.EVM {
		key := rules.TowerEVMKey(in)
		if tw.EVM[key] == nil && !evm[key] {
			vaults++
			bytes += towerEVMRecSize(in)
		}
		evm[key] = true
	}
	return vaults, bytes
}
