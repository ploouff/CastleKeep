package nodes

// The stand-in Solana chain (nodes/sol_sim.go), the part for dollars: the
// little that's needed of Solana's own token programs, and the steps the
// dollar vault program (solana/programs/castlevault-usd) has or does
// differently. TestSolanaSameDollars compares it with the real ones.
//
// A token account's bytes are Solana's: token (32), owner (32), amount (8),
// and at 108 whether it's in use. Of the rest nothing is ever set here.
//
// Test networks only. Not audited.

import (
	"encoding/binary"

	"castlekeep-console/basics"
)

func purseBytes(token, owner SolAddr, units uint64) []byte {
	d := make([]byte, solTokenLen)
	copy(d, token[:])
	copy(d[32:], owner[:])
	binary.LittleEndian.PutUint64(d[64:], units)
	d[108] = 1
	return d
}

// purseIn is the token account at one of a step's places, nil if it isn't one.
func (r *simRun) purseIn(st solTxStep, i int) *solPurse {
	if a := r.at[st.accts[i]]; a.Owner == SolToken {
		return ParseSolPurse(a.Data)
	}
	return nil
}

// put changes how much is in a token account.
func (r *simRun) put(i int, units uint64) { binary.LittleEndian.PutUint64(r.at[i].Data[64:], units) }

// token is the one step of the token program that's sent by itself: a payment
// from one token account to another.
func (r *simRun) token(st solTxStep) any {
	if len(st.data) != 9 || st.data[0] != 3 {
		return "InvalidInstructionData"
	}
	if len(st.accts) < 3 {
		return "NotEnoughAccountKeys"
	}
	from, to := r.purseIn(st, 0), r.purseIn(st, 1)
	units := binary.LittleEndian.Uint64(st.data[1:])
	switch {
	case from == nil || to == nil:
		return "InvalidAccountData"
	case from.Units < units:
		return custom{1}
	case from.token != to.token:
		return custom{3}
	case from.Owner != r.tx.keys[st.accts[2]]:
		return custom{4}
	case st.accts[2] >= r.tx.signs:
		return "MissingRequiredSignature"
	}
	return r.moveDollars(st.accts[0], st.accts[1], units)
}

func (r *simRun) moveDollars(from, to int, units uint64) any {
	if !r.tx.writes(from) || !r.tx.writes(to) {
		return "ReadonlyDataModified"
	}
	if from == to {
		return nil
	}
	a, b := ParseSolPurse(r.at[from].Data), ParseSolPurse(r.at[to].Data)
	if a.Units < units {
		return custom{1}
	}
	r.put(from, a.Units-units)
	r.put(to, b.Units+units)
	return nil
}

// account makes somebody's usual token account, if it isn't there.
func (r *simRun) account(st solTxStep) any {
	if len(st.data) != 1 || st.data[0] != 1 {
		return "InvalidInstructionData"
	}
	if len(st.accts) < 6 {
		return "NotEnoughAccountKeys"
	}
	key := func(i int) SolAddr { return r.tx.keys[st.accts[i]] }
	who, token := key(2), key(3)
	if key(1) != solAccountOf(who, token) || key(5) != SolToken { // (the address is made from the token program's too)
		return "InvalidSeeds"
	}
	if have := r.purseIn(st, 1); have != nil {
		if have.Owner != who {
			return custom{0} // ("the owner is wrong")
		}
		return nil
	}
	if t := r.at[st.accts[3]]; t.Owner != SolToken || len(t.Data) != solMintLen {
		return "IllegalOwner"
	}
	if key(4) != SolSystem {
		return "MissingAccount"
	}
	return r.make(st.accts[0], st.accts[1], SolToken, purseBytes(token, who, 0))
}

// make makes an account that holds this, and as much SOL as it has to.
func (r *simRun) make(payer, at int, owner SolAddr, data []byte) any {
	a := r.at[at]
	need := solRent(len(data))
	if e := r.move(payer, at, need-min(a.Lamports, need)); e != nil {
		return e
	}
	a.Owner, a.Data = owner, data
	return nil
}

// ------------------------------------------ the dollar program's own steps

// canPay: the token account at place i belongs to who, and has this much.
func (r *simRun) canPay(st solTxStep, i int, who, token SolAddr, units uint64) any {
	switch from := r.purseIn(st, i); {
	case from == nil || from.token != token || from.Owner != who:
		return custom{26}
	case from.Units < units:
		return custom{25}
	}
	return nil
}

// calls: the program can only call another one that the step names, at place i.
func (r *simRun) calls(st solTxStep, i int, program SolAddr) any {
	if r.tx.keys[st.accts[i]] != program {
		return "MissingAccount"
	}
	return nil
}

// openDollars is open's second half: user, vault, purse, the user's token
// account and the token.
func (r *simRun) openDollars(p SolProgram, st solTxStep, v *SolVault) any {
	key := func(i int) SolAddr { return r.tx.keys[st.accts[i]] }
	switch {
	case key(2) != p.Purse(key(1)), key(4) != p.Dollar():
		return custom{5}
	case r.at[st.accts[4]].Owner != SolToken:
		return custom{26}
	}
	if v.Amount > 0 {
		if e := r.canPay(st, 3, v.User, p.Dollar(), v.Amount); e != nil {
			return e
		}
	}
	for i, program := range []SolAddr{SolSystem, SolToken} {
		if e := r.calls(st, 5+i, program); e != nil {
			return e
		}
	}
	if e := r.make(st.accts[0], st.accts[1], p.Addr, v.bytes()); e != nil {
		return e
	}
	if e := r.make(st.accts[0], st.accts[2], SolToken, purseBytes(p.Dollar(), key(1), 0)); e != nil || v.Amount == 0 {
		return e
	}
	return r.moveDollars(st.accts[3], st.accts[2], v.Amount)
}

// takeDollars is the exchange adding some: itself, the vault, its purse and
// the exchange's token account.
func (r *simRun) takeDollars(p SolProgram, st solTxStep, units uint64) any {
	if r.tx.keys[st.accts[2]] != p.Purse(r.tx.keys[st.accts[1]]) {
		return custom{5}
	}
	purse := r.purseIn(st, 2)
	if purse == nil {
		return custom{26}
	}
	if e := r.canPay(st, 3, r.tx.keys[st.accts[0]], purse.token, units); e != nil {
		return e
	}
	if e := r.calls(st, 4, SolToken); e != nil {
		return e
	}
	return r.moveDollars(st.accts[3], st.accts[2], units)
}

// payDollars pays from a vault's purse: the vault, whose part it is, the
// purse and that side's token account.
func (r *simRun) payDollars(p SolProgram, st solTxStep, units uint64) any {
	key := func(i int) SolAddr { return r.tx.keys[st.accts[i]] }
	if key(2) != p.Purse(key(0)) {
		return custom{5}
	}
	if units == 0 {
		return nil
	}
	purse := r.purseIn(st, 2)
	if purse == nil {
		return custom{26}
	}
	if key(3) != solAccountOf(key(1), purse.token) {
		return custom{5}
	}
	if to := r.purseIn(st, 3); to == nil || to.Owner != key(1) {
		return custom{26}
	}
	if e := r.calls(st, 4, SolToken); e != nil {
		return e
	}
	return r.moveDollars(st.accts[2], st.accts[3], units)
}

// closePurse takes a vault's purse away: what's still in it goes to the user.
func (r *simRun) closePurse(p SolProgram, st solTxStep) any {
	if r.tx.keys[st.accts[2]] != p.Purse(r.tx.keys[st.accts[0]]) {
		return custom{5}
	}
	purse := r.purseIn(st, 2)
	if purse == nil {
		return custom{26}
	}
	if purse.Units > 0 {
		if e := r.payDollars(p, st, purse.Units); e != nil {
			return e
		}
	}
	if e := r.calls(st, 4, SolToken); e != nil {
		return e
	}
	if !r.tx.writes(st.accts[2]) || !r.tx.writes(st.accts[1]) {
		return "ReadonlyLamportChange"
	}
	a := r.at[st.accts[2]]
	r.at[st.accts[1]].Lamports += a.Lamports
	*a = SimAcct{}
	return nil
}

// dollar makes the token (8), or some of it for anybody (9).
func (r *simRun) dollar(p SolProgram, st solTxStep, kind byte, d []byte) any {
	key := func(i int) SolAddr { return r.tx.keys[st.accts[i]] }
	if kind == 8 {
		switch a := r.at[st.accts[1]]; {
		case st.accts[0] >= r.tx.signs:
			return custom{22}
		case key(1) != p.Dollar():
			return custom{5}
		case a.Owner != SolSystem:
			return custom{23}
		}
		for i, program := range []SolAddr{SolSystem, SolToken} {
			if e := r.calls(st, 2+i, program); e != nil {
				return e
			}
		}
		token := make([]byte, solMintLen) // who may make more (4+32), how many there are (8), decimals, in use, who may freeze (4+32)
		at := key(1)
		token[0], token[44], token[45] = 1, 8, 1
		copy(token[4:], at[:])
		return r.make(st.accts[0], st.accts[1], SolToken, token)
	}
	units := binary.LittleEndian.Uint64(d)
	a, to := r.at[st.accts[0]], r.purseIn(st, 1)
	switch {
	case key(0) != p.Dollar():
		return custom{5}
	case a.Owner != SolToken:
		return custom{26}
	case units > basics.USDStockMint:
		return custom{24}
	case to == nil:
		return custom{26}
	case key(2) != SolToken:
		return "MissingAccount"
	case to.token != key(0):
		return custom{3} // (the token program's: another token)
	case !r.tx.writes(st.accts[0]) || !r.tx.writes(st.accts[1]):
		return "ReadonlyDataModified"
	}
	all := binary.LittleEndian.Uint64(a.Data[36:])
	if all+units < units {
		return custom{14} // (the token program's: too many)
	}
	binary.LittleEndian.PutUint64(a.Data[36:], all+units)
	r.put(st.accts[1], to.Units+units)
	return nil
}
