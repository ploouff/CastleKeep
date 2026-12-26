package main

// Dollars on Solana (separate programs + browser wallet): "usdsol", next to
// the dollars on the EVM networks (chain_evm_dollars.go) and used the same way.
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
//     belongs to it, at an address made from theirs (solProgram.dollarsOf).
//     Having one takes a little SOL. A wallet makes its own when it opens its
//     first dollar vault, and pays for it; so does whoever sends dollars to an
//     address that has none.
//   - The token has 8 decimals: its smallest part is one of our units.
//   - Fees, and what accounts have to hold, are in SOL, not in dollars.
//
// Test networks only. Not audited.

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

//go:embed contract/CastleVaultUSDSOL.so
var castleVaultUSDSOL []byte

const (
	solTokenLen  = 165
	solMintLen   = 82
	solTokenRent = (128 + solTokenLen) * 6960 // what a token account has to hold, at most

	// Opening a dollar vault, at most: the vault, its purse and the wallet's
	// own token account.
	solOpenUSD = solVaultRent + 2*solTokenRent
)

var (
	solToken      = mustSolAddr("TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA")
	solAssociated = mustSolAddr("ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL")

	// solSimDollars is where the stand-in chain has the program (chain_sol_sim.go).
	solSimDollars = solAddr(sha256.Sum256([]byte("castlekeep dollar vault program (local)")))
)

// isSol: this coin is on Solana (SOL, or the dollars there).
func isSol(chain string) bool { return netOf(chain) == solID }

// ------------------------------------------------------------------ addresses and steps

// dollar is where the token is.
func (p solProgram) dollar() solAddr {
	a, _ := solProgramAddress(p.addr, []byte("dollar"))
	return a
}

// purse is the token account of a vault.
func (p solProgram) purse(vault solAddr) solAddr {
	a, _ := solProgramAddress(p.addr, []byte("purse"), vault[:])
	return a
}

// dollarsOf is somebody's usual token account for the dollar.
func (p solProgram) dollarsOf(who solAddr) solAddr {
	return solAccountOf(who, p.dollar())
}

func solAccountOf(who, token solAddr) solAddr {
	a, _ := solProgramAddress(solAssociated, who[:], solToken[:], token[:])
	return a
}

// makeAccount makes somebody's usual token account if it isn't there.
func (p solProgram) makeAccount(payer, who solAddr) solStep {
	d := p.dollar()
	return solStep{solAssociated, []solAcct{{payer, true, true}, {solAccountOf(who, d), false, true}, {addr: who}, {addr: d}, {addr: solSystem}, {addr: solToken}}, []byte{1}}
}

// makeDollar makes the token, which can happen once.
func (p solProgram) makeDollar(payer solAddr) solStep {
	return p.step(8, nil, solAcct{payer, true, true}, solAcct{p.dollar(), false, true}, solAcct{addr: solSystem}, solAcct{addr: solToken})
}

// mint makes more test dollars, for whoever's token account it is.
func (p solProgram) mint(account solAddr, units uint64) solStep {
	return p.step(9, le64(units), solAcct{p.dollar(), false, true}, solAcct{account, false, true}, solAcct{addr: solToken})
}

// solMove sends dollars from one token account to another.
func solMove(owner, from, to solAddr, units uint64) solStep {
	return solStep{solToken, []solAcct{{from, false, true}, {to, false, true}, {owner, true, false}}, append([]byte{3}, le64(units)...)}
}

// ------------------------------------------------------------------ reading

// solPurse is what a token account says: which token, whose, how much.
type solPurse struct {
	token, owner solAddr
	units        uint64
}

func parseSolPurse(d []byte) *solPurse {
	if len(d) != solTokenLen || d[108] != 1 { // (1: in use, not frozen)
		return nil
	}
	p := &solPurse{units: binary.LittleEndian.Uint64(d[64:])}
	copy(p.token[:], d)
	copy(p.owner[:], d[32:])
	return p
}

// solPurseOf reads somebody's usual token account; nil if there's none, or if
// it isn't theirs any more.
func (e *EthEngine) solPurseOf(who solAddr) (*solPurse, error) {
	p, err := e.solProgram()
	if err != nil {
		return nil, err
	}
	d, _, err := e.sol.node.data(solToken, p.dollarsOf(who))
	if err != nil || d == nil {
		return nil, err
	}
	if a := parseSolPurse(d); a != nil && a.owner == who && a.token == p.dollar() {
		return a, nil
	}
	return nil, nil
}

// solCoins is coinsOf for dollars on Solana.
func (e *EthEngine) solCoins(addr string) (*big.Int, error) {
	who, err := parseSolAddr(addr)
	if err != nil {
		return nil, err
	}
	a, err := e.solPurseOf(who)
	if err != nil || a == nil {
		return big.NewInt(0), err
	}
	return unitsWei(a.units), nil
}

func unitsWei(units uint64) *big.Int {
	return new(big.Int).Mul(new(big.Int).SetUint64(units), big.NewInt(weiPerUnit))
}

// solFreeCoins is freeDollars: less what this program's transactions that
// aren't in a block yet take.
func (e *EthEngine) solFreeCoins(addr string) (*big.Int, error) {
	e.solDone()
	has, err := e.solCoins(addr)
	if err != nil {
		return nil, err
	}
	p, err := e.solProgram()
	if err != nil {
		return nil, err
	}
	who, _ := parseSolAddr(addr)
	mine := p.dollarsOf(who)
	left := new(big.Int).Set(has)
	for _, t := range e.out.from(0) {
		if !t.gone.IsZero() {
			continue
		}
		b, _ := base64.StdEncoding.DecodeString(t.raw[strings.LastIndex(t.raw, ":")+1:])
		tx, err := readSolTx(b)
		if err != nil {
			continue
		}
		for _, s := range tx.steps {
			from, units := -1, []byte(nil)
			switch program := tx.keys[s.program]; {
			case program == solToken && len(s.data) == 9 && s.data[0] == 3 && len(s.accts) == 3:
				from, units = s.accts[0], s.data[1:]
			case program == p.addr && len(s.data) == 57 && s.data[0] == 0 && len(s.accts) > 3: // a new vault
				from, units = s.accts[3], s.data[49:]
			case program == p.addr && len(s.data) == 9 && s.data[0] == 1 && len(s.accts) > 3: // the exchange adds some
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
func (e *EthEngine) solHolds(steps []solStep) (lamports uint64) {
	for _, s := range steps {
		switch {
		case s.program == solAssociated:
			lamports += solTokenRent
		case e.dollars && s.program.String() == e.contract && len(s.data) > 0 && s.data[0] == 0:
			lamports += solVaultRent + solTokenRent
		case e.dollars && s.program.String() == e.contract && len(s.data) > 0 && s.data[0] == 8:
			lamports += (128 + solMintLen) * 6960
		}
	}
	return lamports
}

// solOpenDollars is openVault for dollars: what to send to open one with this
// many units in it (0 is fine), from me.
func (e *EthEngine) solOpenDollars(p solProgram, me, exch solAddr, num uint64, delay, units int64) (string, error) {
	free, err := e.solFreeCoins(me.String())
	if err != nil {
		return "", err
	}
	if fromWei(free) < units {
		return "", userErr("Your wallet has %s outside a vault.", fmtCoin(fromWei(free), "USD"))
	}
	if token, _, err := e.sol.node.data(solToken, p.dollar()); err != nil {
		return "", err
	} else if token == nil {
		return "", userErr("The exchange is still making the test dollars on Solana. That takes a block or two: try again then.")
	}
	mine, err := e.solPurseOf(me)
	if err != nil {
		return "", err
	}
	need := uint64(solOpenUSD + solKeep)
	steps := []solStep{p.open(me, exch, num, time.Duration(delay)*time.Second, uint64(units))}
	if mine == nil { // the dollars go here when the vault closes
		steps = append([]solStep{p.makeAccount(me, me)}, steps...)
	} else {
		need -= solTokenRent
	}
	left, err := e.solFree(me.String())
	if err != nil {
		return "", err
	}
	if left.Cmp(lamportsWei(need)) < 0 {
		return "", userErr("You need up to %s in your wallet to open a dollar vault on Solana: its accounts hold a little while they're there, and the rest is for network fees. Your wallet has %s.",
			fmtCoin(solUnits(need), "SOL"), fmtCoin(fromWei(left), "SOL"))
	}
	return solData(steps), nil
}

// solOwn starts a payout with making this program's own token account, if it's
// gone and gets something. (Nobody pays for somebody else's: they can.)
func (e *EthEngine) solOwn(p solProgram, v *solVault, user uint64) []solStep {
	if !e.dollars {
		return nil
	}
	me, err := parseSolAddr(e.sender)
	if err != nil || me != v.User && me != v.Exchange || me == v.User && user == 0 || me == v.Exchange && user >= v.Amount {
		return nil
	}
	if mine, err := e.solPurseOf(me); err != nil || mine != nil {
		return nil
	}
	return []solStep{p.makeAccount(me, me)}
}

// solPayout: Solana refused a transaction only because of a payout in it:
// somebody's account can't take its part now.
func solPayout(err error) bool {
	var no *solRefused
	return errors.As(err, &no) && (no.code == 26 || strings.Contains(no.why, "0.00089088"))
}

// solStock is usdStock on Solana (x.mu held): the token, the exchange's own
// account for it, and enough dollars in it.
func (x *Exchange) solStock(xe *xEth) {
	p, err := xe.c.solProgram()
	me, err2 := parseSolAddr(xe.addr)
	if err != nil || err2 != nil {
		return
	}
	token, _, err := xe.c.sol.node.data(solToken, p.dollar())
	if err != nil {
		return
	}
	mine, err := xe.c.solPurseOf(me)
	if err != nil {
		return
	}
	has := int64(0)
	if mine != nil {
		has = int64(min(mine.units, 1<<62))
	}
	xe.stocked, xe.setupNote = has > 0, ""
	if has >= usdStockLow {
		return
	}
	var steps []solStep
	if token == nil {
		steps = append(steps, p.makeDollar(me))
	}
	if mine == nil {
		steps = append(steps, p.makeAccount(me, me))
	}
	steps = append(steps, p.mint(p.dollarsOf(me), usdStockMint))
	const what = "Making test dollars"
	hash, err := xe.c.sendRaw(map[string]string{"from": xe.addr, "to": xe.c.contract, "data": solData(steps)}, &TxInfo{Label: what}, "sent", "refused")
	if err != nil {
		xe.setupNote, xe.lastTry = "Couldn't get its test dollars yet: "+revertReason(err), time.Now().Add(5*setupEvery)
		return
	}
	xe.deployTx, xe.setupNote = hash, what+" (transaction "+hash+")."
}

// solUSDSend quotes or sends dollars on Solana (usdSendTo; w.mu held). free
// is what the wallet can send of them.
func (w *Wallet) solUSDSend(we *wEth, to string, r SendReq, sats, free, most int64, send bool) (SendQuote, error) {
	quiet := userErr("Couldn't ask the network just now. Try again in a moment.")
	p, err := we.c.solProgram()
	who, err2 := parseSolAddr(to)
	me, err3 := parseSolAddr(we.addr)
	if err != nil || err2 != nil || err3 != nil {
		return SendQuote{}, quiet
	}
	n := we.c.sol.node
	if _, _, err := n.data(solSystem, who); nodeQuiet(err) {
		return SendQuote{}, quiet
	} else if err != nil {
		return SendQuote{}, userErr("That address is an account of a program (a token account, say), not somebody's wallet. Ask for the wallet's own address.")
	}
	theirs, _, err := n.data(solToken, p.dollarsOf(who))
	if err != nil {
		return SendQuote{}, quiet
	}
	fee := uint64(solSignFee)
	steps := []solStep{solMove(me, p.dollarsOf(me), p.dollarsOf(who), uint64(sats))}
	note := "The network fee comes out of your SOL, not your dollars"
	if theirs == nil {
		steps = append([]solStep{p.makeAccount(me, who)}, steps...)
		fee += solTokenRent
		note = "They have never had these dollars, so your wallet makes them an account for it: that's most of the fee. It comes out of your SOL, not your dollars"
	} else if a := parseSolPurse(theirs); a == nil || a.owner != who {
		return SendQuote{}, userErr("That address can't take dollars: its dollar account belongs to somebody else now.")
	}
	keep := uint64(0)
	if w.solOpen() {
		keep = solKeep
	}
	bal, err := we.c.solFree(we.addr)
	if err != nil {
		return SendQuote{}, quiet
	}
	// What stays in the wallet has to be nothing, or enough for an address to exist.
	need := fee + max(keep, solEmptyRent)
	if bal.Cmp(lamportsWei(need)) < 0 && (keep > 0 || bal.Cmp(lamportsWei(fee)) != 0) {
		return SendQuote{}, userErr("Sending dollars needs up to %s of test SOL in your wallet for Solana's network fee%s, and it has %s.", fmtCoin(solUnits(need), "SOL"),
			map[bool]string{true: " and for leaving your open vault alone", false: ""}[keep > 0], fmtCoin(fromWei(bal), "SOL"))
	}
	q := SendQuote{Chain: we.id, Address: to, Who: r.who, pay: r.pay, Kind: "address on Solana", Sats: sats, Fee: solUnits(fee), FeeIn: "SOL", Total: sats, Left: free - sats, Most: most,
		Note: note, Warn: "They're test dollars: whoever gets them needs a Castlekeep wallet to see them."}
	if !send {
		return q, nil
	}
	return w.evmPay(we, q, map[string]string{"from": we.addr, "to": to, "data": solData(steps)})
}

// solOpen: a vault of this wallet's on Solana is open, of SOL or of dollars
// (w.mu held).
func (w *Wallet) solOpen() bool {
	return w.anyOpen(solID, false) || w.anyOpen(usdOn(solID), false)
}

// ------------------------------------------------------------------ the program

// solBin is the code this engine's vault program must have.
func (e *EthEngine) solBin() []byte {
	if e.dollars {
		return castleVaultUSDSOL
	}
	return castleVaultSOL
}

// solStandIn is where the stand-in chain has this engine's program.
func (e *EthEngine) solStandIn() solAddr {
	if e.dollars {
		return solSimDollars
	}
	return solSimProgram
}

// solSetupUSD puts the dollar program on the network after the first one.
// done: it's there. (x.mu held)
func (x *Exchange) solSetupUSD(xe, usd *xEth) (done bool) {
	c := usd.c
	if c.contract != "" {
		return true
	}
	if time.Since(xe.lastTry) < setupEvery {
		return false
	}
	xe.lastTry = time.Now()
	if xe.lookup != nil && len(c.sol.sent) == 0 {
		if at := xe.lookup().USD; at != "" && c.codeOK(at) {
			c.contract, xe.setupNote, xe.lastTry = at, "", time.Time{}
			fmt.Printf("%s: using the CastleVaultUSD program at %s\n", evmName(xe.id), at)
			return true
		}
	}
	addr, note, err := c.solDeploy(xe.key)
	if err != nil {
		note = "Couldn't put the dollar program on the network yet: " + err.Error()
		xe.lastTry = time.Now().Add(5 * setupEvery)
	}
	if note != "" {
		note = "Dollars: " + note
	}
	if note != "" && note != xe.setupNote {
		fmt.Printf("%s: %s\n", evmName(xe.id), note)
	}
	xe.setupNote = note
	if err == nil && addr != "" {
		c.contract, xe.setupNote, xe.lastTry = addr, "", time.Time{}
		fmt.Printf("%s: the exchange put the CastleVaultUSD program at %s\n", evmName(xe.id), addr)
	}
	return c.contract != ""
}
