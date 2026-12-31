package rules

// The rules between a wallet and its watchtower (rules/rules.go). The watchtower
// holds no keys of the user's and believes nothing it's sent beyond what these
// check; and what it holds only ever moves forward. The wallet believes only
// those of its answers that carry the wallet's own marks.

import (
	"fmt"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

// ------------------------------------------------------------------ what the watchtower takes

func CheckTowerUTXO(v *talk.TowerUTXOVault) error {
	if v == nil || v.Chain == "" || v.VaultID == "" || len(v.VaultID) > 64 || len(v.Gens) > 1000 || len(v.Breaches) > 100000 {
		return basics.UserErr("A vault in the update is malformed.")
	}
	for _, g := range v.Gens {
		if g == nil {
			return basics.UserErr("A vault generation in the update is empty.")
		}
		exit, err := chainhash.NewHashFromStr(g.ExitTxid)
		if err != nil {
			return basics.UserErr("A vault generation has a bad exit request id.")
		}
		if len(g.Marks[0])+len(g.Marks[1]) > 64 {
			return basics.UserErr("A vault generation's marks are too long.")
		}
		if g.Latest == "" {
			continue
		}
		tx, err := nodes.ParseTxHex(g.Latest)
		if err != nil || len(tx.TxIn) != 1 || tx.TxIn[0].PreviousOutPoint != (wire.OutPoint{Hash: *exit, Index: 0}) {
			return basics.UserErr("State #%d doesn't spend its exit request.", g.LatestIndex)
		}
	}
	for _, b := range v.Breaches {
		if b == nil {
			return basics.UserErr("A revoked state in the update is empty.")
		}
		st, err := chainhash.NewHashFromStr(b.StateTxid)
		if err != nil {
			return basics.UserErr("Revoked state #%d has a bad id.", b.Index)
		}
		if b.Exit != "" {
			if _, err := chainhash.NewHashFromStr(b.Exit); err != nil {
				return basics.UserErr("Revoked state #%d has a bad exit request id.", b.Index)
			}
		}
		tx, err := nodes.ParseTxHex(b.Sweep)
		if err != nil || len(tx.TxIn) != 1 || tx.TxIn[0].PreviousOutPoint.Hash != *st {
			return basics.UserErr("The penalty sweep for state #%d doesn't spend that state.", b.Index)
		}
	}
	return nil
}

func CheckTowerEVM(v *talk.TowerEVMVault) error {
	n := 65
	if v != nil && v.PQ {
		n = PQSigLen
	}
	if v != nil && nodes.IsSol(v.Chain) {
		n = 64
	}
	if v == nil || !nodes.IsEVM(v.Chain) || len(v.UserSig) != n || len(v.ExchSig) != n || v.Index < 0 || v.UserSats < 0 {
		return basics.UserErr("An EVM vault in the update is malformed.")
	}
	if _, ok := nodes.VaultNumber(v.Chain, v.VaultID); !ok {
		return basics.UserErr("An EVM vault in the update has a bad number.")
	}
	good := basics.IsEVMAddr(v.Contract)
	if nodes.IsSol(v.Chain) {
		_, err := nodes.ParseSolAddr(v.Contract)
		good = err == nil && !v.PQ
	}
	if v.Contract != "" && !good {
		return basics.UserErr("An EVM vault in the update has a bad contract address.")
	}
	return nil
}

// MergeTowerUTXO adds what's new. A generation's newest state only ever moves
// forward (an update can never bring back an older state), and penalty sweeps
// are only ever added.
func MergeTowerUTXO(all map[string]*talk.TowerUTXOVault, in *talk.TowerUTXOVault) {
	key := in.Chain + "/" + in.VaultID
	have := all[key]
	if have == nil {
		have = &talk.TowerUTXOVault{Chain: in.Chain, VaultID: in.VaultID}
		all[key] = have
	}
	for _, g := range in.Gens {
		var old *talk.TowerGen
		for _, h := range have.Gens {
			if h.ExitTxid == g.ExitTxid {
				old = h
			}
		}
		if old == nil {
			have.Gens = append(have.Gens, &talk.TowerGen{ExitTxid: g.ExitTxid, LatestIndex: g.LatestIndex, Latest: g.Latest, Agreed: g.Agreed, Marks: g.Marks})
			continue
		}
		if old.Sent == "" && g.LatestIndex >= old.LatestIndex {
			old.LatestIndex, old.Latest, old.Marks[0] = g.LatestIndex, g.Latest, g.Marks[0]
		}
		if g.Agreed == 0 || g.Agreed > old.Agreed {
			old.Agreed, old.Marks[1] = g.Agreed, g.Marks[1]
		}
	}
	known := map[string]*talk.TowerBreach{}
	for _, b := range have.Breaches {
		known[b.StateTxid] = b
	}
	for _, b := range in.Breaches {
		if old := known[b.StateTxid]; old == nil {
			old = &talk.TowerBreach{Index: b.Index, StateTxid: b.StateTxid, Exit: b.Exit, Sweep: b.Sweep}
			have.Breaches = append(have.Breaches, old)
			known[b.StateTxid] = old
		} else if old.Exit == "" {
			old.Exit = b.Exit // from a wallet that didn't say yet
		}
	}
	have.Done = in.Done // (what closed it may be gone again)
}

// TowerEVMKey names an EVM vault in a wallet's record (the two contracts
// number their vaults separately).
func TowerEVMKey(v *talk.TowerEVMVault) string {
	if v.PQ {
		return v.Chain + "/q" + v.VaultID
	}
	return v.Chain + "/" + v.VaultID
}

func MergeTowerEVM(all map[string]*talk.TowerEVMVault, in *talk.TowerEVMVault) {
	key := TowerEVMKey(in)
	have := all[key]
	if have == nil {
		have = &talk.TowerEVMVault{Chain: in.Chain, VaultID: in.VaultID, PQ: in.PQ, Index: -1}
		all[key] = have
	}
	if have.Contract == "" {
		have.Contract = in.Contract
	}
	if in.Index >= have.Index {
		have.Index, have.UserSats, have.Least, have.UserSig, have.ExchSig = in.Index, in.UserSats, in.Least, in.UserSig, in.ExchSig
	}
	have.Done = in.Done // (what closed it may be gone again)
}

// ------------------------------------------------------------------ what the wallet takes from it

// TowerMarks are what the wallet puts on a state it gives its watchtower, made
// with the vault's key k. When the watchtower says what it has, the wallet looks
// for them (OwnMarks): otherwise anyone running a watchtower could keep it from
// publishing its newest state by speaking of a newer one.
func TowerMarks(k *btcec.PrivateKey, exit string, index int, state string, agreed int) (m [2][]byte) {
	for i, s := range []string{fmt.Sprintf("newest %s %d %s", exit, index, state), fmt.Sprintf("agreed %s %d", exit, agreed)} {
		m[i] = basics.MacOf(k.Serialize(), "castlekeep-tower-mark "+s)[:16]
	}
	return m
}

// OwnMarks: the watchtower's answer n carries the marks of the wallet with the
// vault key k.
func OwnMarks(k *btcec.PrivateKey, n talk.TowerNewest) bool {
	m := TowerMarks(k, n.Exit, n.Index, n.State, n.Agreed)
	return basics.SameSecret(string(m[0]), string(n.Marks[0])) && basics.SameSecret(string(m[1]), string(n.Marks[1]))
}
