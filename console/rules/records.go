package rules

import (
	"errors"

	"castlekeep-console/talk"
)

// VaultRec is the part of a Bitcoin/Litecoin vault both sides keep.
type VaultRec struct {
	Def    talk.DefRec
	Gens   []talk.GenRec
	States []talk.StateRec
}

func SaveVault(d *VaultDef, gens []*Vgen, states []*Pstate) VaultRec {
	r := VaultRec{Def: talk.DefRec{User: d.User, Exch: d.exch, UserPay: d.UserPay, ExchPay: d.ExchPay, Delay: d.Delay, D2: d.D2,
		Anchors: d.Anchors, MuSig2: d.Musig, NoDust: d.NoDust}}
	if d.Hidden {
		r.Def.Hidden, r.Def.UserChain, r.Def.ExchChain, r.Def.UserAnchor, r.Def.UserSweep = true, d.UcRaw, d.xcRaw, d.UserAnchor, d.UserSweep
	}
	for _, g := range gens {
		r.Gens = append(r.Gens, GenRecOf(g))
	}
	for _, s := range states {
		r.States = append(r.States, StateRecOf(s))
	}
	return r
}

func StateRecOf(s *Pstate) talk.StateRec {
	return talk.StateRec{Index: s.Index, Gen: s.Gen, Label: s.Label, UserSats: s.UserSats, ExchSats: s.ExchSats,
		RHash: s.RHash, UHash: s.UHash, UserSigE: s.UserSigE, ExchSigU: s.ExchSigU, RSecret: s.RSecret, USecret: s.USecret, Revoked: s.Revoked}
}

// LoadState rebuilds one state of generation g.
func (d *VaultDef) LoadState(g *Vgen, sr talk.StateRec) (*Pstate, error) {
	s, err := d.BuildState(g, sr.Index, sr.Gen, sr.Label, sr.UserSats, sr.ExchSats, sr.RHash, sr.UHash)
	if err != nil {
		return nil, err
	}
	s.UserSigE, s.ExchSigU, s.RSecret, s.USecret, s.Revoked = sr.UserSigE, sr.ExchSigU, sr.RSecret, sr.USecret, sr.Revoked
	return s, nil
}

func GenRecOf(g *Vgen) talk.GenRec {
	return talk.GenRec{Out: g.VaultOut, Amt: g.VaultAmt, UserDep: g.UserDep, ExchDep: g.ExchDep, ExitSigU: g.ExitSigU, ExitSigX: g.ExitSigX, RefundSigU: g.RefundSigU, RefundSigX: g.RefundSigX}
}

// LoadGen rebuilds generation number i.
func (d *VaultDef) LoadGen(i int, gr talk.GenRec) *Vgen {
	g := d.BuildGen(i, gr.Out, gr.Amt, gr.UserDep, gr.ExchDep)
	g.ExitSigU, g.ExitSigX, g.RefundSigU, g.RefundSigX = gr.ExitSigU, gr.ExitSigX, gr.RefundSigU, gr.RefundSigX
	return g
}

// Load rebuilds the vault definition, its generations and states.
func (r VaultRec) Load() (*VaultDef, []*Vgen, []*Pstate, error) {
	var d *VaultDef
	var err error
	if r.Def.Delay < 1 || r.Def.Delay > 65535 || r.Def.D2 < 1 || r.Def.D2 > 65535 { // blocks
		return nil, nil, nil, errors.New("a saved waiting time is damaged")
	}
	if r.Def.Hidden {
		d, err = NewHiddenDef(r.Def.UserChain, r.Def.ExchChain, r.Def.UserPay, r.Def.UserAnchor, r.Def.UserSweep, r.Def.ExchPay, r.Def.Delay, r.Def.D2)
	} else {
		d, err = NewVaultDef(r.Def.User, r.Def.Exch, r.Def.UserPay, r.Def.ExchPay, r.Def.Delay, r.Def.D2)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	d.NoDust = r.Def.NoDust
	if !d.Hidden {
		d.Anchors = r.Def.Anchors
		if err := d.SetMuSig2(r.Def.MuSig2); err != nil {
			return nil, nil, nil, err
		}
	}
	var gens []*Vgen
	for i, gr := range r.Gens {
		if gr.UserDep < 0 || gr.ExchDep < 0 || gr.UserDep+gr.ExchDep <= 0 {
			return nil, nil, nil, errors.New("a saved deposit is damaged")
		}
		gens = append(gens, d.LoadGen(i, gr))
	}
	var states []*Pstate
	for _, sr := range r.States {
		if sr.Gen < 0 || sr.Gen >= len(gens) {
			return nil, nil, nil, errors.New("a saved state points at a missing generation")
		}
		s, err := d.LoadState(gens[sr.Gen], sr)
		if err != nil {
			return nil, nil, nil, err
		}
		states = append(states, s)
	}
	return d, gens, states, nil
}

func StateIndex(states []*Pstate, s *Pstate) int {
	for i, x := range states {
		if x == s {
			return i
		}
	}
	return -1
}

func StateAt(states []*Pstate, i int) *Pstate {
	if i < 0 || i >= len(states) {
		return nil
	}
	return states[i]
}

func EthStateRecs(ss []*EthState) []talk.EthStateRec {
	out := []talk.EthStateRec{}
	for _, s := range ss {
		out = append(out, EthStateRecOf(s))
	}
	return out
}

// WEthStateRecs is EthStateRecs for the wallet's own file. It never uses an
// older state's signatures (the contract takes the newest), and on a
// quantum-resistant vault they'd be nearly 7 KB a trade, so only the last few
// states keep theirs.
func WEthStateRecs(ss []*EthState) []talk.EthStateRec {
	out := EthStateRecs(ss)
	for i := 0; i < len(out)-4; i++ {
		out[i].UserSig, out[i].ExchSig = nil, nil
	}
	return out
}

func EthStateRecOf(s *EthState) talk.EthStateRec {
	return talk.EthStateRec{Index: s.Index, Label: s.Label, UserSats: s.UserSats, ExchSats: s.ExchSats, Height: s.Height, UserSig: s.UserSig, ExchSig: s.ExchSig}
}

func EthStateLoad(r talk.EthStateRec) *EthState {
	return &EthState{Index: r.Index, Label: r.Label, UserSats: r.UserSats, ExchSats: r.ExchSats, Height: r.Height, UserSig: r.UserSig, ExchSig: r.ExchSig}
}

func EthStatesLoad(rs []talk.EthStateRec) []*EthState {
	var out []*EthState
	for _, r := range rs {
		out = append(out, EthStateLoad(r))
	}
	return out
}

// PQBookRec is a book of one-time keys: its secret seed and the first page
// not used yet. (The tree is rebuilt from the seed.)
type PQBookRec struct {
	Seed []byte
	Next int
	Key  []byte
}

// PQSideRec is one side's part of a quantum-resistant vault.
type PQSideRec struct {
	Book     PQBookRec
	TheirKey []byte
	TheirMax int
}

func PQBookRecOf(b *PQBook) PQBookRec { return PQBookRec{b.seed, b.Next, b.Key()} }

func (r PQBookRec) Load() *PQBook {
	b := PQBookFrom(r.Seed, r.Next)
	if len(r.Key) == 32 {
		b.key = r.Key
	}
	return b
}

func PQSideRecOf(p *PQSide) *PQSideRec {
	if p == nil {
		return nil
	}
	return &PQSideRec{PQBookRecOf(p.Book), p.TheirKey, p.TheirMax}
}

// Load gives the side back. The wallet asks the exchange about its pages
// again before signing (synced false): the file may be an old backup.
func (r *PQSideRec) Load() *PQSide {
	if r == nil {
		return nil
	}
	return &PQSide{Book: r.Book.Load(), TheirKey: r.TheirKey, TheirMax: r.TheirMax}
}
