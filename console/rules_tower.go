package main

// The rules between a wallet and its watchtower (rules.go). The watchtower
// holds no keys of the user's and believes nothing it's sent beyond what these
// check; and what it holds only ever moves forward. The wallet believes only
// those of its answers that carry the wallet's own marks.

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

// ------------------------------------------------------------------ what the watchtower takes

func checkTowerUTXO(v *TowerUTXOVault) error {
	if v == nil || v.Chain == "" || v.VaultID == "" || len(v.VaultID) > 64 || len(v.Gens) > 1000 || len(v.Breaches) > 100000 {
		return userErr("A vault in the update is malformed.")
	}
	for _, g := range v.Gens {
		if g == nil {
			return userErr("A vault generation in the update is empty.")
		}
		exit, err := chainhash.NewHashFromStr(g.ExitTxid)
		if err != nil {
			return userErr("A vault generation has a bad exit request id.")
		}
		if len(g.Marks[0])+len(g.Marks[1]) > 64 {
			return userErr("A vault generation's marks are too long.")
		}
		if g.Latest == "" {
			continue
		}
		tx, err := parseTxHex(g.Latest)
		if err != nil || len(tx.TxIn) != 1 || tx.TxIn[0].PreviousOutPoint != (wire.OutPoint{Hash: *exit, Index: 0}) {
			return userErr("State #%d doesn't spend its exit request.", g.LatestIndex)
		}
	}
	for _, b := range v.Breaches {
		if b == nil {
			return userErr("A revoked state in the update is empty.")
		}
		st, err := chainhash.NewHashFromStr(b.StateTxid)
		if err != nil {
			return userErr("Revoked state #%d has a bad id.", b.Index)
		}
		if b.Exit != "" {
			if _, err := chainhash.NewHashFromStr(b.Exit); err != nil {
				return userErr("Revoked state #%d has a bad exit request id.", b.Index)
			}
		}
		tx, err := parseTxHex(b.Sweep)
		if err != nil || len(tx.TxIn) != 1 || tx.TxIn[0].PreviousOutPoint.Hash != *st {
			return userErr("The penalty sweep for state #%d doesn't spend that state.", b.Index)
		}
	}
	return nil
}

func checkTowerEVM(v *TowerEVMVault) error {
	n := 65
	if v != nil && v.PQ {
		n = pqSigLen
	}
	if v != nil && isSol(v.Chain) {
		n = 64
	}
	if v == nil || !isEVM(v.Chain) || len(v.UserSig) != n || len(v.ExchSig) != n || v.Index < 0 || v.UserSats < 0 {
		return userErr("An EVM vault in the update is malformed.")
	}
	if _, ok := vaultNumber(v.Chain, v.VaultID); !ok {
		return userErr("An EVM vault in the update has a bad number.")
	}
	good := isEVMAddr(v.Contract)
	if isSol(v.Chain) {
		_, err := parseSolAddr(v.Contract)
		good = err == nil && !v.PQ
	}
	if v.Contract != "" && !good {
		return userErr("An EVM vault in the update has a bad contract address.")
	}
	return nil
}

// mergeTowerUTXO adds what's new. A generation's newest state only ever moves
// forward (an update can never bring back an older state), and penalty sweeps
// are only ever added.
func mergeTowerUTXO(all map[string]*TowerUTXOVault, in *TowerUTXOVault) {
	key := in.Chain + "/" + in.VaultID
	have := all[key]
	if have == nil {
		have = &TowerUTXOVault{Chain: in.Chain, VaultID: in.VaultID}
		all[key] = have
	}
	for _, g := range in.Gens {
		var old *TowerGen
		for _, h := range have.Gens {
			if h.ExitTxid == g.ExitTxid {
				old = h
			}
		}
		if old == nil {
			have.Gens = append(have.Gens, &TowerGen{ExitTxid: g.ExitTxid, LatestIndex: g.LatestIndex, Latest: g.Latest, Agreed: g.Agreed, Marks: g.Marks})
			continue
		}
		if old.Sent == "" && g.LatestIndex >= old.LatestIndex {
			old.LatestIndex, old.Latest, old.Marks[0] = g.LatestIndex, g.Latest, g.Marks[0]
		}
		if g.Agreed == 0 || g.Agreed > old.Agreed {
			old.Agreed, old.Marks[1] = g.Agreed, g.Marks[1]
		}
	}
	known := map[string]*TowerBreach{}
	for _, b := range have.Breaches {
		known[b.StateTxid] = b
	}
	for _, b := range in.Breaches {
		if old := known[b.StateTxid]; old == nil {
			old = &TowerBreach{Index: b.Index, StateTxid: b.StateTxid, Exit: b.Exit, Sweep: b.Sweep}
			have.Breaches = append(have.Breaches, old)
			known[b.StateTxid] = old
		} else if old.Exit == "" {
			old.Exit = b.Exit // from a wallet that didn't say yet
		}
	}
	have.Done = in.Done // (what closed it may be gone again)
}

// towerEVMKey names an EVM vault in a wallet's record (the two contracts
// number their vaults separately).
func towerEVMKey(v *TowerEVMVault) string {
	if v.PQ {
		return v.Chain + "/q" + v.VaultID
	}
	return v.Chain + "/" + v.VaultID
}

func mergeTowerEVM(all map[string]*TowerEVMVault, in *TowerEVMVault) {
	key := towerEVMKey(in)
	have := all[key]
	if have == nil {
		have = &TowerEVMVault{Chain: in.Chain, VaultID: in.VaultID, PQ: in.PQ, Index: -1}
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

// towerMarks are what the wallet puts on a state it gives its watchtower, made
// with the vault's key k. When the watchtower says what it has, the wallet looks
// for them (ownMarks): otherwise anyone running a watchtower could keep it from
// publishing its newest state by speaking of a newer one.
func towerMarks(k *btcec.PrivateKey, exit string, index int, state string, agreed int) (m [2][]byte) {
	for i, s := range []string{fmt.Sprintf("newest %s %d %s", exit, index, state), fmt.Sprintf("agreed %s %d", exit, agreed)} {
		h := hmac.New(sha256.New, k.Serialize())
		h.Write([]byte("castlekeep-tower-mark " + s))
		m[i] = h.Sum(nil)[:16]
	}
	return m
}

// ownMarks: the watchtower's answer n carries the marks of the wallet with the
// vault key k.
func ownMarks(k *btcec.PrivateKey, n TowerNewest) bool {
	m := towerMarks(k, n.Exit, n.Index, n.State, n.Agreed)
	return hmac.Equal(m[0], n.Marks[0]) && hmac.Equal(m[1], n.Marks[1])
}
