package nodes

// Dollars on Solana (separate programs + browser wallet): "usdsol", next to
// the dollars on the EVM networks (nodes/evm_dollars.go) and used the same way.
//
// They're in a second vault program (solana/programs/castlevault-usd, built
// into contract/CastleVaultUSDSOL.so): castlevault's steps, rules and signed
// messages, but holding a token. Its engine is an EthEngine with both sol and
// dollars set, sharing the key, the node and the waiting transactions with
// SOL's. This file is what's different:
//
//   - The dollar is a token of Solana's own token program, at an address made
//     from the vault program's. It's made up: anyone can make more of it.
//   - Dollars aren't at somebody's address itself, but in a token account that
//     belongs to it, at an address made from theirs (SolProgram.dollarsOf).
//     Having one takes a little SOL. A wallet makes its own when it opens its
//     first dollar vault, and pays for it; so does whoever sends dollars to an
//     address that has none.
//   - The token has 8 decimals: its smallest part is one of our units.
//   - Fees, and what accounts have to hold, are in SOL, not in dollars.
//
// Test networks only. Not audited.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math/big"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/contract"
)

var castleVaultUSDSOL = contract.USDSOL

const (
	solTokenLen  = 165
	solMintLen   = 82
	SolTokenRent = (128 + solTokenLen) * 6960 // what a token account has to hold, at most

	// Opening a dollar vault, at most: the vault, its purse and the wallet's
	// own token account.
	SolOpenUSD = basics.SolVaultRent + 2*SolTokenRent
)

var (
	SolToken      = MustSolAddr("TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA")
	solAssociated = MustSolAddr("ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL")

	// SolSimDollars is where the stand-in chain has the program (nodes/sol_sim.go).
	SolSimDollars = SolAddr(sha256.Sum256([]byte("castlekeep dollar vault program (local)")))
)

// IsSol: this coin is on Solana (SOL, or the dollars there).
func IsSol(chain string) bool { return basics.NetOf(chain) == basics.SolID }

// ------------------------------------------------------------------ addresses and steps

// Dollar is where the token is.
func (p SolProgram) Dollar() SolAddr {
	a, _ := solProgramAddress(p.Addr, []byte("dollar"))
	return a
}

// Purse is the token account of a vault.
func (p SolProgram) Purse(vault SolAddr) SolAddr {
	a, _ := solProgramAddress(p.Addr, []byte("purse"), vault[:])
	return a
}

// DollarsOf is somebody's usual token account for the dollar.
func (p SolProgram) DollarsOf(who SolAddr) SolAddr {
	return solAccountOf(who, p.Dollar())
}

func solAccountOf(who, token SolAddr) SolAddr {
	a, _ := solProgramAddress(solAssociated, who[:], SolToken[:], token[:])
	return a
}

// MakeAccount makes somebody's usual token account if it isn't there.
func (p SolProgram) MakeAccount(payer, who SolAddr) SolStep {
	d := p.Dollar()
	return SolStep{solAssociated, []SolAcct{{payer, true, true}, {solAccountOf(who, d), false, true}, {Addr: who}, {Addr: d}, {Addr: SolSystem}, {Addr: SolToken}}, []byte{1}}
}

// MakeDollar makes the token, which can happen once.
func (p SolProgram) MakeDollar(payer SolAddr) SolStep {
	return p.step(8, nil, SolAcct{payer, true, true}, SolAcct{p.Dollar(), false, true}, SolAcct{Addr: SolSystem}, SolAcct{Addr: SolToken})
}

// Mint makes more test dollars, for whoever's token account it is.
func (p SolProgram) Mint(account SolAddr, units uint64) SolStep {
	return p.step(9, Le64(units), SolAcct{p.Dollar(), false, true}, SolAcct{account, false, true}, SolAcct{Addr: SolToken})
}

// SolMove sends dollars from one token account to another.
func SolMove(owner, from, to SolAddr, units uint64) SolStep {
	return SolStep{SolToken, []SolAcct{{from, false, true}, {to, false, true}, {owner, true, false}}, append([]byte{3}, Le64(units)...)}
}

// ------------------------------------------------------------------ reading

// solPurse is what a token account says: which token, whose, how much.
type solPurse struct {
	token, Owner SolAddr
	Units        uint64
}

func ParseSolPurse(d []byte) *solPurse {
	if len(d) != solTokenLen || d[108] != 1 { // (1: in use, not frozen)
		return nil
	}
	p := &solPurse{Units: binary.LittleEndian.Uint64(d[64:])}
	copy(p.token[:], d)
	copy(p.Owner[:], d[32:])
	return p
}

// SolPurseOf reads somebody's usual token account; nil if there's none, or if
// it isn't theirs any more.
func (e *EthEngine) SolPurseOf(who SolAddr) (*solPurse, error) {
	p, err := e.SolProgram()
	if err != nil {
		return nil, err
	}
	d, _, err := e.Sol.Node.Data(SolToken, p.DollarsOf(who))
	if err != nil || d == nil {
		return nil, err
	}
	if a := ParseSolPurse(d); a != nil && a.Owner == who && a.token == p.Dollar() {
		return a, nil
	}
	return nil, nil
}

// solCoins is coinsOf for dollars on Solana.
func (e *EthEngine) solCoins(addr string) (*big.Int, error) {
	who, err := ParseSolAddr(addr)
	if err != nil {
		return nil, err
	}
	a, err := e.SolPurseOf(who)
	if err != nil || a == nil {
		return big.NewInt(0), err
	}
	return unitsWei(a.Units), nil
}

func unitsWei(units uint64) *big.Int {
	return new(big.Int).Mul(new(big.Int).SetUint64(units), big.NewInt(basics.WeiPerUnit))
}

// solFreeCoins is freeDollars: less what this program's transactions that
// aren't in a block yet take.
func (e *EthEngine) solFreeCoins(addr string) (*big.Int, error) {
	e.solDone()
	has, err := e.solCoins(addr)
	if err != nil {
		return nil, err
	}
	p, err := e.SolProgram()
	if err != nil {
		return nil, err
	}
	who, _ := ParseSolAddr(addr)
	mine := p.DollarsOf(who)
	left := new(big.Int).Set(has)
	for _, t := range e.Out.From(0) {
		if !t.gone.IsZero() {
			continue
		}
		b, _ := base64.StdEncoding.DecodeString(t.Raw[strings.LastIndex(t.Raw, ":")+1:])
		tx, err := readSolTx(b)
		if err != nil {
			continue
		}
		for _, s := range tx.steps {
			from, units := -1, []byte(nil)
			switch program := tx.keys[s.program]; {
			case program == SolToken && len(s.data) == 9 && s.data[0] == 3 && len(s.accts) == 3:
				from, units = s.accts[0], s.data[1:]
			case program == p.Addr && len(s.data) == 57 && s.data[0] == 0 && len(s.accts) > 3: // a new vault
				from, units = s.accts[3], s.data[49:]
			case program == p.Addr && len(s.data) == 9 && s.data[0] == 1 && len(s.accts) > 3: // the exchange adds some
				from, units = s.accts[3], s.data[1:]
			}
			if from >= 0 && tx.keys[from] == mine {
				left.Sub(left, unitsWei(binary.LittleEndian.Uint64(units)))
			}
		}
	}
	if left.Sign() < 0 {
		left.SetInt64(0)
	}
	return left, nil
}

// ------------------------------------------------------------------ sending

// solHolds is what the accounts a transaction makes have to hold, at most.
// (Payments and vaults of SOL say so themselves.)
func (e *EthEngine) solHolds(steps []SolStep) (lamports uint64) {
	for _, s := range steps {
		switch {
		case s.Program == solAssociated:
			lamports += SolTokenRent
		case e.Dollars && s.Program.String() == e.Contract && len(s.Data) > 0 && s.Data[0] == 0:
			lamports += basics.SolVaultRent + SolTokenRent
		case e.Dollars && s.Program.String() == e.Contract && len(s.Data) > 0 && s.Data[0] == 8:
			lamports += (128 + solMintLen) * 6960
		}
	}
	return lamports
}

// solOpenDollars is openVault for dollars: what to send to open one with this
// many units in it (0 is fine), from me.
func (e *EthEngine) solOpenDollars(p SolProgram, me, exch SolAddr, num uint64, delay, units int64) (string, error) {
	free, err := e.solFreeCoins(me.String())
	if err != nil {
		return "", err
	}
	if FromWei(free) < units {
		return "", basics.UserErr("Your wallet has %s outside a vault.", basics.FmtCoin(FromWei(free), "USD"))
	}
	if token, _, err := e.Sol.Node.Data(SolToken, p.Dollar()); err != nil {
		return "", err
	} else if token == nil {
		return "", basics.UserErr("The exchange is still making the test dollars on Solana. That takes a block or two: try again then.")
	}
	mine, err := e.SolPurseOf(me)
	if err != nil {
		return "", err
	}
	need := uint64(SolOpenUSD + basics.SolKeep)
	steps := []SolStep{p.Open(me, exch, num, time.Duration(delay)*time.Second, uint64(units))}
	if mine == nil { // the dollars go here when the vault closes
		steps = append([]SolStep{p.MakeAccount(me, me)}, steps...)
	} else {
		need -= SolTokenRent
	}
	left, err := e.SolFree(me.String())
	if err != nil {
		return "", err
	}
	if left.Cmp(LamportsWei(need)) < 0 {
		return "", basics.UserErr("You need up to %s in your wallet to open a dollar vault on Solana: its accounts hold a little while they're there, and the rest is for network fees. Your wallet has %s.",
			basics.FmtCoin(SolUnits(need), "SOL"), basics.FmtCoin(FromWei(left), "SOL"))
	}
	return SolData(steps), nil
}

// solOwn starts a payout with making this program's own token account, if it's
// gone and gets something. (Nobody pays for somebody else's: they can.)
func (e *EthEngine) solOwn(p SolProgram, v *SolVault, user uint64) []SolStep {
	if !e.Dollars {
		return nil
	}
	me, err := ParseSolAddr(e.Sender)
	if err != nil || me != v.User && me != v.Exchange || me == v.User && user == 0 || me == v.Exchange && user >= v.Amount {
		return nil
	}
	if mine, err := e.SolPurseOf(me); err != nil || mine != nil {
		return nil
	}
	return []SolStep{p.MakeAccount(me, me)}
}

// solPayout: Solana refused a transaction only because of a payout in it:
// somebody's account can't take its part now.
func solPayout(err error) bool {
	var no *SolRefused
	return errors.As(err, &no) && (no.Code == 26 || strings.Contains(no.Why, "0.00089088"))
}

// ------------------------------------------------------------------ the program

// solBin is the code this engine's vault program must have.
func (e *EthEngine) solBin() []byte {
	if e.Dollars {
		return castleVaultUSDSOL
	}
	return castleVaultSOL
}

// solStandIn is where the stand-in chain has this engine's program.
func (e *EthEngine) solStandIn() SolAddr {
	if e.Dollars {
		return SolSimDollars
	}
	return SolSimProgram
}
