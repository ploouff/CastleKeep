package main

// Solana for the separate programs and the browser wallet.
//
// A Solana vault follows the same steps as one on Ethereum: the exchange
// proposes a split, the wallet signs it, then the exchange does; during an
// exit only a newer state counts. So SOL is one more coin in x.evm and w.evm,
// and this file is what an EthEngine does differently when sol is set: other
// addresses, signatures and transactions (chain_sol.go has those), and the
// vault program instead of a contract.
//
//   - Amounts inside an EthEngine are in wei, 1e18 to a coin. A lamport is
//     1e9 of them.
//   - The key in the saved file is an ordinary 32-byte secret, as for the
//     other coins; the Solana key is made from it (solKeyOf).
//   - A vault's number is its address and the slot it was opened in. An
//     address can be used again after its vault is gone, but never in the
//     same slot, so a number means one vault for good. Before the deposit is
//     in a block the slot isn't known yet, and is 0.
//   - A transaction is only good for about a minute. One that didn't make it
//     in time can't happen any more (solLost), and whoever needed it starts
//     over.
//   - An account has to hold a little SOL (rent), about 0.002 for a vault.
//     The wallet gets it back one more exit window after the vault closed
//     (solTidy).
//
// Test networks only. Not audited.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcutil/base58"
)

const (
	solID         = "sol"
	weiPerLamport = weiPerUnit / lamportsPerUnit

	// What an account has to hold goes by its size. 6960 lamports a byte is what
	// Solana has always asked; its test network asks less by now (2575 on
	// 2026-12-25). The vault program takes what the network says, so these are
	// the most it can be: enough to keep back, never what somebody is told they
	// paid.
	solSignFee   = 5000                       // lamports for each signature in a transaction
	solEmptyRent = 128 * 6960                 // the least an address holds, unless it's empty
	solVaultRent = (128 + solVaultLen) * 6960 // and a vault, on top of its coins

	// What the wallet keeps back when it locks or sends everything: enough for
	// the address itself and a good number of steps with the vault.
	solKeep = solEmptyRent + 40*3*solSignFee
)

var (
	solClockAt = mustSolAddr("SysvarC1ock11111111111111111111111111111111")
	solSysvars = mustSolAddr("Sysvar1111111111111111111111111111111111111")
)

// solChain is what Solana looks like in a list of coins.
func solChain() evmChain {
	return evmChain{ID: solID, Name: "Solana", Ticker: "SOL", BlockSecs: 1, Price: 150, Color: "#9945FF", Badge: "S",
		Network: "devnet", RPC: "https://api.devnet.solana.com", Explorer: "https://explorer.solana.com"}
}

type solBack struct {
	node  *solNode
	sim   *solSim              // tests: the stand-in chain behind node
	first map[string]time.Time // when solLost first looked for a transaction it has no copy of
	tidy  time.Time            // when solTidy last looked

	netMu  sync.Mutex // public networks: which one the node is on (solNet)
	netOK  bool
	netBad error
	netAt  time.Time

	sent map[string]time.Time // public networks: what puts the program there and isn't done yet (solDeploy)
	note string
}

// solLight is newEthLight for Solana.
func solLight(ep EthEndpoint) *EthEngine {
	e := newEthLight(ep)
	e.usdContract = ep.USDContract
	e.sol = &solBack{node: &solNode{url: ep.URL, final: ep.Public}, first: map[string]time.Time{}}
	e.sol.node.via = func(method string, params []any) (json.RawMessage, error) {
		if err := e.solNet(); err != nil {
			return nil, err
		}
		return e.call(method, params...)
	}
	return e
}

// lightFor is a light engine for a coin on one of these networks.
func lightFor(chain string, ep EthEndpoint) *EthEngine {
	if isSol(chain) {
		return solLight(ep)
	}
	return newEthLight(ep)
}

func (e *EthEngine) solProgram() (solProgram, error) {
	a, err := parseSolAddr(e.contract)
	return solProgram{a, e.dollars}, err
}

// solPer is how many of the smallest parts of its coin make one of our units:
// lamports, or for dollars parts of the token.
func (e *EthEngine) solPer() uint64 {
	if e.dollars {
		return 1
	}
	return lamportsPerUnit
}

// ------------------------------------------------------------------ keys, numbers

// solKeyOf is the Solana key that goes with a saved secret.
func solKeyOf(k *btcec.PrivateKey) ed25519.PrivateKey {
	seed := sha256.Sum256(append([]byte("castlekeep-solana-key"), k.Serialize()...))
	return ed25519.NewKeyFromSeed(seed[:])
}

func solVaultID(at solAddr, opened uint64) *big.Int {
	return new(big.Int).SetBytes(append(append([]byte{}, at[:]...), binary.BigEndian.AppendUint64(nil, opened)...))
}

func solVaultOf(id *big.Int) (at solAddr, opened uint64) {
	if id == nil || id.BitLen() > 320 || id.Sign() < 0 {
		return solAddr{}, 0
	}
	b := id.FillBytes(make([]byte, 40))
	copy(at[:], b)
	return at, binary.BigEndian.Uint64(b[32:])
}

// vaultName is a vault's number for people to read.
func vaultName(id *big.Int) string {
	if id.BitLen() <= 256 {
		return id.String()
	}
	at, _ := solVaultOf(id)
	s := at.String()
	return s[:4] + "…" + s[len(s)-4:]
}

// vaultLabel is vaultName for a vault's name in a message or a file.
func vaultLabel(chain, key string) string {
	if !isSol(chain) {
		return key
	}
	if id, ok := vaultNumber(chain, key); ok {
		return vaultName(id)
	}
	return key
}

// numbered: the vault's number is complete, so signatures can be made for it.
func (e *EthEngine) numbered(id *big.Int) bool {
	if e.sol == nil {
		return true
	}
	_, opened := solVaultOf(id)
	return opened != 0
}

// addrOf is a key's address on this engine's network.
func (e *EthEngine) addrOf(k *btcec.PrivateKey) string {
	if e.sol != nil {
		return solAddrOf(solKeyOf(k)).String()
	}
	return ethAddress(k)
}

// addrOK says whether this could be an address here.
func (e *EthEngine) addrOK(a string) bool {
	if e.sol != nil {
		_, err := parseSolAddr(a)
		return err == nil
	}
	return isEVMAddr(a)
}

// solSaid is what both sides sign for a state, or to settle (tag says which).
func (e *EthEngine) solSaid(tag string, id *big.Int, nonce, user int64) []byte {
	at, opened := solVaultOf(id)
	if opened == 0 || nonce < 0 || user < 0 {
		return nil
	}
	if tag == "castlekeep-settle" {
		return solSettleMsg(at, opened, uint64(nonce), uint64(user)*e.solPer())
	}
	return solStateMsg(at, opened, uint64(nonce), uint64(user)*e.solPer())
}

// signFor signs a state or settle message with an ordinary key.
func (e *EthEngine) signFor(k *btcec.PrivateKey, tag string, id *big.Int, nonce, user int64) ([]byte, error) {
	if e.sol == nil {
		return signDigest(k, e.digest(tag, id, nonce, user)), nil
	}
	m := e.solSaid(tag, id, nonce, user)
	if m == nil {
		return nil, userErr("The vault's deposit isn't in a block yet, so nothing can be signed for it.")
	}
	return ed25519.Sign(solKeyOf(k), m), nil
}

// signedBy checks such a signature.
func (e *EthEngine) signedBy(addr, tag string, id *big.Int, nonce, user int64, sig []byte) bool {
	if e.sol == nil {
		return strings.EqualFold(recoverAddr(e.digest(tag, id, nonce, user), sig), addr)
	}
	return solSigned(addr, e.solSaid(tag, id, nonce, user), sig)
}

func solSigned(addr string, msg, sig []byte) bool {
	a, err := parseSolAddr(addr)
	return err == nil && msg != nil && len(sig) == ed25519.SignatureSize && ed25519.Verify(a[:], msg, sig)
}

// signClaim signs that a vault belongs to an account at the exchange
// (claimDigest, app_shared.go).
func (e *EthEngine) signClaim(k *btcec.PrivateKey, id *big.Int, account string) []byte {
	d := claimDigest(e.chainID, e.contract, id.String(), account)
	if e.sol != nil {
		return ed25519.Sign(solKeyOf(k), append([]byte("castlekeep-claim"), d...))
	}
	return signDigest(k, d)
}

func (e *EthEngine) claimedBy(addr string, id *big.Int, account string, sig []byte) bool {
	d := claimDigest(e.chainID, e.contract, id.String(), account)
	if e.sol != nil {
		return solSigned(addr, append([]byte("castlekeep-claim"), d...), sig)
	}
	return strings.EqualFold(recoverAddr(d, sig), addr)
}

// ------------------------------------------------------------------ reading

func solUnits(lamports uint64) int64 { return int64(lamports / lamportsPerUnit) }

func lamportsWei(l uint64) *big.Int {
	return new(big.Int).Mul(new(big.Int).SetUint64(l), big.NewInt(weiPerLamport))
}

// solVaultNow reads a vault's account; nil if this vault isn't there. gone:
// it was there once, and isn't any more.
func (e *EthEngine) solVaultNow(id *big.Int) (v *solVault, gone bool, err error) {
	p, err := e.solProgram()
	if err != nil {
		return nil, false, err
	}
	at, opened := solVaultOf(id)
	v, slot, err := e.sol.node.vaultAt(p.addr, at)
	if err != nil {
		return nil, false, err
	}
	if v != nil && (opened == 0 || v.Opened == opened) {
		return v, false, nil
	}
	if opened == 0 {
		return nil, false, nil
	}
	if slot <= opened {
		return nil, false, errors.New("this node hasn't caught up with the vault yet")
	}
	return nil, true, nil
}

func (e *EthEngine) solReadVault(id *big.Int) (ethChainVault, error) {
	v, gone, err := e.solVaultNow(id)
	if err != nil {
		return ethChainVault{}, errors.New("couldn't read the vault")
	}
	if v == nil {
		return ethChainVault{closed: gone, gone: gone}, nil
	}
	if v.Amount > 1<<62 { // (nobody has that much; it wouldn't fit in the numbers here)
		return ethChainVault{}, errors.New("that vault holds more than can be true")
	}
	units := func(n uint64) int64 { return int64(n / e.solPer()) }
	return ethChainVault{user: v.User.String(), exchange: v.Exchange.String(), amount: units(v.Amount), userDep: units(v.UserDep),
		exchDep: units(v.ExchDep), exitDelay: int64(v.ExitDelay), exitStart: int64(v.ExitStart), bestNonce: int64(v.Nonce),
		bestUser: units(v.UserAmount), hasBest: v.HasState, closed: v.Status != 0}, nil
}

// solNow is the chain's own clock, the one the vault program goes by.
func (e *EthEngine) solNow() (slot uint64, unix int64) {
	d, _, err := e.sol.node.data(solSysvars, solClockAt)
	if err != nil || len(d) < 40 {
		return 0, 0
	}
	return binary.LittleEndian.Uint64(d), int64(binary.LittleEndian.Uint64(d[32:]))
}

func (e *EthEngine) solBalance(addr string) (*big.Int, error) {
	a, err := parseSolAddr(addr)
	if err != nil {
		return nil, err
	}
	l, err := e.sol.node.balance(a)
	return lamportsWei(l), err
}

// solDone takes what's in a block by now off the list of waiting ones: the
// balance, read after this, has it already.
func (e *EthEngine) solDone() {
	for _, t := range e.out.from(0) {
		if t.gone.IsZero() {
			e.receipt(t.hash)
		}
	}
}

// solFree is the balance less what this program's own transactions that
// aren't in a block yet will take.
func (e *EthEngine) solFree(addr string) (*big.Int, error) {
	e.solDone()
	bal, err := e.solBalance(addr)
	if err != nil {
		return nil, err
	}
	left := new(big.Int).Set(bal)
	for _, t := range e.out.from(0) {
		if t.gone.IsZero() {
			left.Sub(left, t.cost)
		}
	}
	if left.Sign() < 0 {
		left.SetInt64(0)
	}
	return left, nil
}

// solOwned lists the vaults with this address as the user's (at 8) or the
// exchange's (at 40).
func (e *EthEngine) solOwned(match map[int]string) (map[solAddr]*solVault, error) {
	p, err := e.solProgram()
	if err != nil {
		return nil, err
	}
	filters := []any{map[string]int{"dataSize": solVaultLen}}
	for at, addr := range match {
		filters = append(filters, map[string]any{"memcmp": map[string]any{"offset": at, "bytes": addr}})
	}
	var r []struct {
		Pubkey  string
		Account struct{ Data []string }
	}
	err = e.sol.node.ask("getProgramAccounts", &r, p.addr.String(),
		map[string]any{"commitment": e.sol.node.level(), "encoding": "base64", "filters": filters})
	if err != nil {
		return nil, err
	}
	out := map[solAddr]*solVault{}
	for _, a := range r {
		at, err := parseSolAddr(a.Pubkey)
		if err != nil || len(a.Account.Data) == 0 {
			continue
		}
		d, err := base64.StdEncoding.DecodeString(a.Account.Data[0])
		if err != nil {
			continue
		}
		if v, err := parseSolVault(d); err == nil {
			out[at] = v
		}
	}
	return out, nil
}

// ------------------------------------------------------------------ the program

var (
	solLoader = mustSolAddr("BPFLoaderUpgradeab1e11111111111111111111111")
)

// solCode says whether the program at addr is exactly the one built into this
// version, and nobody can change it any more. An error: the node didn't say.
func (e *EthEngine) solCode(addr string) (bool, error) {
	at, err := parseSolAddr(addr)
	if err != nil {
		return false, nil
	}
	code := e.solBin()
	if !e.public && at == e.solStandIn() {
		return true, nil // the stand-in chain (chain_sol_sim.go)
	}
	n := e.sol.node
	d, _, err := n.data(solLoader, at)
	if err != nil || len(d) != 36 || binary.LittleEndian.Uint32(d) != 2 { // (2: a program, which says where its code is)
		return false, quietOnly(err)
	}
	copy(at[:], d[4:])
	d, _, err = n.data(solLoader, at)
	if err != nil || len(d) < 45+len(code) || binary.LittleEndian.Uint32(d) != 3 {
		return false, quietOnly(err)
	}
	if d[12] != 0 { // somebody can still replace the code
		return false, nil
	}
	d = d[45:]
	return bytes.Equal(d[:len(code)], code) && len(bytes.Trim(d[len(code):], "\x00")) == 0, nil
}

func quietOnly(err error) error {
	if nodeQuiet(err) {
		return err
	}
	return nil
}

// canRead is an error if the node doesn't answer questions about an address.
func (e *EthEngine) canRead(addr string) error {
	if e.sol != nil {
		_, err := e.solCode(addr)
		return err
	}
	_, err := e.callStr("eth_getCode", addr, "latest")
	return err
}

// ------------------------------------------------------------------ the steps

// solPlan is what sendRaw gets as data: the steps of one transaction, or a
// few ways to do it, best first. The next one is tried when Solana refuses
// one because a payout would leave too little in somebody's account.
type solPlan [][]solPlanStep

type solPlanStep struct {
	Program solAddr
	Accts   []solPlanAcct
	Data    []byte
}

type solPlanAcct struct {
	Addr          solAddr
	Signs, Writes bool
}

func solData(ways ...[]solStep) string {
	var p solPlan
	for _, w := range ways {
		steps := []solPlanStep{}
		for _, s := range w {
			st := solPlanStep{Program: s.program, Data: s.data}
			for _, a := range s.accts {
				st.Accts = append(st.Accts, solPlanAcct{a.addr, a.signs, a.writes})
			}
			steps = append(steps, st)
		}
		p = append(p, steps)
	}
	b, _ := json.Marshal(p)
	return "sol:" + string(b)
}

func solSteps(data string) (ways [][]solStep, err error) {
	var p solPlan
	if err := json.Unmarshal([]byte(strings.TrimPrefix(data, "sol:")), &p); err != nil {
		return nil, err
	}
	for _, w := range p {
		var steps []solStep
		for _, s := range w {
			st := solStep{program: s.Program, data: s.Data}
			for _, a := range s.Accts {
				st.accts = append(st.accts, solAcct{a.Addr, a.Signs, a.Writes})
			}
			steps = append(steps, st)
		}
		ways = append(ways, steps)
	}
	return ways, nil
}

// openVault makes the number of a new vault, and what to send to open it. (On
// Ethereum the number is a guess until the deposit is in a block.)
func (e *EthEngine) openVault(k *btcec.PrivateKey, exch string, delay, sats int64) (id, value *big.Int, data string, err error) {
	if e.sol == nil {
		b, err := e.ethCall(calldata("nextId()"))
		if err != nil || len(b) < 32 {
			return nil, nil, "", errors.New("couldn't read the contract")
		}
		id = new(big.Int).SetBytes(b[:32])
		if e.dollars {
			data, err = e.openUSD(k, exch, delay, sats)
			return id, nil, data, err
		}
		return id, toWei(sats), calldata("open(address,uint64)", wordAddr(exch), wordU(delay)), nil
	}
	p, err := e.solProgram()
	if err != nil {
		return nil, nil, "", err
	}
	x, err := parseSolAddr(exch)
	if err != nil {
		return nil, nil, "", err
	}
	var n [8]byte
	if _, err := rand.Read(n[:]); err != nil {
		return nil, nil, "", err
	}
	num, me := binary.LittleEndian.Uint64(n[:]), solAddrOf(solKeyOf(k))
	if e.dollars {
		data, err = e.solOpenDollars(p, me, x, num, delay, sats)
		return solVaultID(solVaultAddr(p.addr, me, x, num), 0), nil, data, err
	}
	left, err := e.solFree(me.String())
	if err != nil {
		return nil, nil, "", err
	}
	if room := fromWei(left) - solUnits(solVaultRent+solKeep); sats > room {
		return nil, nil, "", userErr("You can lock at most %s: the vault's account can take up to %s until the vault is closed, and %s stays in your wallet for network fees, so you can always get out alone.",
			fmtCoin(max(0, room), "SOL"), fmtCoin(solUnits(solVaultRent), "SOL"), fmtCoin(solUnits(solKeep), "SOL"))
	}
	st := p.open(me, x, num, time.Duration(delay)*time.Second, uint64(sats)*lamportsPerUnit)
	return solVaultID(solVaultAddr(p.addr, me, x, num), 0), new(big.Int).Add(toWei(sats), lamportsWei(solVaultRent)), solData([]solStep{st}), nil
}

// fundCall is the exchange adding coins to a vault.
func (e *EthEngine) fundCall(from string, id *big.Int, sats int64) (value *big.Int, data string) {
	switch {
	case e.sol != nil:
		p, _ := e.solProgram()
		me, err := parseSolAddr(from)
		if err != nil {
			return nil, solData()
		}
		if at, _ := solVaultOf(id); e.dollars {
			return nil, solData([]solStep{p.fund(me, at, uint64(sats))})
		} else {
			return toWei(sats), solData([]solStep{p.fund(me, at, uint64(sats)*lamportsPerUnit)})
		}
	case e.dollars:
		return nil, calldata("fund(uint256,uint256)", wordInt(id), wordInt(toWei(sats)))
	}
	return toWei(sats), calldata("fund(uint256)", wordInt(id))
}

// exitCall asks to leave.
func (e *EthEngine) exitCall(from string, id *big.Int) string {
	if e.sol == nil {
		return calldata("requestExit(uint256)", wordInt(id))
	}
	p, _ := e.solProgram()
	me, err := parseSolAddr(from)
	if err != nil {
		return solData()
	}
	at, _ := solVaultOf(id)
	return solData([]solStep{p.exit(me, at)})
}

// finalizeCall pays out after the window.
func (e *EthEngine) finalizeCall(id *big.Int) string {
	if e.sol == nil {
		return calldata("finalize(uint256)", wordInt(id))
	}
	at, _ := solVaultOf(id)
	p, _ := e.solProgram()
	return e.solAndPay(id, -1, func(v *solVault) []solStep { return []solStep{p.finalize(at)} })
}

// solAndPay is a closing step followed by both payouts, or by fewer if
// somebody's account can't take its part yet (solTidy tries that again). user
// is the user's part, -1: what the vault says.
func (e *EthEngine) solAndPay(id *big.Int, user int64, first func(v *solVault) []solStep) string {
	v, _, err := e.solVaultNow(id)
	p, err2 := e.solProgram()
	if err != nil || err2 != nil || v == nil {
		return solData()
	}
	at, _ := solVaultOf(id)
	u, x := p.pay(at, v.User), p.pay(at, v.Exchange)
	part := v.UserDep
	if user >= 0 {
		part = uint64(user) * e.solPer()
	} else if v.HasState {
		part = v.UserAmount
	}
	own := e.solOwn(p, v, part)
	with := func(more ...solStep) []solStep {
		if len(more) > 0 { // (the signature check has to stay right before its step)
			more = append(append([]solStep{}, own...), more...)
		}
		return append(first(v), more...)
	}
	return solData(with(u, x), with(u), with(x), with())
}

// solSettleData is settle(), with both signatures on the settle message.
func (e *EthEngine) solSettleData(id *big.Int, nonce, user int64, us, xs []byte) string {
	at, _ := solVaultOf(id)
	p, _ := e.solProgram()
	m := e.solSaid("castlekeep-settle", id, nonce, user)
	if m == nil || len(us) != 64 || len(xs) != 64 {
		return solData()
	}
	return e.solAndPay(id, user, func(v *solVault) []solStep {
		return []solStep{solBothSigned(v.User, v.Exchange, us, xs, m), p.settle(at, uint64(nonce), uint64(user)*e.solPer())}
	})
}

// submitFor is the data to submit a state during an exit.
func (e *EthEngine) submitFor(pq bool, id *big.Int, st *ethState) string {
	if e.sol == nil {
		return ethSubmit(pq, id, st)
	}
	v, _, err := e.solVaultNow(id)
	p, err2 := e.solProgram()
	m := e.solSaid("castlekeep-state", id, int64(st.Index), st.UserSats)
	if err != nil || err2 != nil || v == nil || m == nil || len(st.userSig) != 64 || len(st.exchSig) != 64 {
		return solData()
	}
	at, _ := solVaultOf(id)
	return solData([]solStep{solBothSigned(v.User, v.Exchange, st.userSig, st.exchSig, m),
		p.submit(at, uint64(st.Index), uint64(st.UserSats)*e.solPer())})
}

// ------------------------------------------------------------------ sending

func solTransfer(from, to solAddr, lamports uint64) solStep {
	return solStep{program: solSystem, accts: []solAcct{{from, true, true}, {to, false, true}}, data: append([]byte{2, 0, 0, 0}, le64(lamports)...)}
}

// solFeeOf is the network's fee for a transaction signed by one key.
func solFeeOf(steps []solStep) uint64 {
	n := 1
	for _, s := range steps {
		if s.program == solEd25519 && len(s.data) > 0 {
			n += int(s.data[0])
		}
	}
	return uint64(n) * solSignFee
}

// solSend is sendSigned for Solana.
func (e *EthEngine) solSend(tx map[string]string, key *btcec.PrivateKey, before func(hash string) error) (string, error) {
	k := solKeyOf(key)
	value := new(big.Int).Quo(hexBig(tx["value"]), big.NewInt(weiPerLamport)).Uint64()
	var ways [][]solStep
	if tx["data"] == "" {
		to, err := parseSolAddr(tx["to"])
		if err != nil {
			return "", err
		}
		if tx["to"] == e.contract {
			return "", errors.New("coins sent to the program itself would be lost")
		}
		ways = [][]solStep{{solTransfer(solAddrOf(k), to, value)}}
	} else {
		var err error
		if ways, err = solSteps(tx["data"]); err != nil {
			return "", err
		}
	}
	err := error(userErr("Couldn't read the vault from the network just now. Try again in a moment."))
	for _, steps := range ways {
		var hash string
		if hash, err = e.solSendOne(steps, k, value, before); err == nil || !solPayout(err) {
			return hash, err
		}
	}
	return "", err
}

func (e *EthEngine) solSendOne(steps []solStep, k ed25519.PrivateKey, value uint64, before func(hash string) error) (string, error) {
	from := solAddrOf(k).String()
	cost := lamportsWei(value + solFeeOf(steps) + e.solHolds(steps))
	if left, err := e.solFree(from); err != nil {
		return "", err
	} else if left.Cmp(cost) < 0 {
		bal, err := e.solBalance(from)
		if err != nil {
			return "", err
		}
		if bal.Cmp(cost) >= 0 {
			return "", errPromised
		}
		return "", userErr("This needs %s with the network's fee, and there's %s.", fmtCoin(fromWei(cost)+1, "SOL"), fmtCoin(fromWei(bal), "SOL"))
	}
	block, until, err := e.sol.node.blockUntil()
	if err != nil {
		return "", err
	}
	raw, id, err := solSign(block, steps, k)
	if err != nil {
		return "", err
	}
	t := &evmSent{hash: id, raw: fmt.Sprintf("sol:%d:%s:%s", until, cost, base64.StdEncoding.EncodeToString(raw)), nonce: until, cost: cost}
	e.out.keep(t)
	if before != nil {
		if err := before(id); err != nil {
			e.out.drop(id)
			return "", err
		}
	}
	err = e.sol.node.ask("sendTransaction", nil, base64.StdEncoding.EncodeToString(raw),
		map[string]string{"encoding": "base64", "preflightCommitment": "confirmed"})
	if nodeQuiet(err) {
		return id, err
	}
	if err != nil && !strings.Contains(err.Error(), "AlreadyProcessed") {
		e.out.drop(id)
		return "", err
	}
	e.reads().forget()
	return id, nil
}

// solSent reads a transaction kept in a file back.
func solSent(raw string) *evmSent {
	f := strings.Split(raw, ":")
	if len(f) != 4 || f[0] != "sol" {
		return nil
	}
	until, err := strconv.ParseUint(f[1], 10, 64)
	cost, ok := new(big.Int).SetString(f[2], 10)
	b, err2 := base64.StdEncoding.DecodeString(f[3])
	if err != nil || err2 != nil || !ok || len(b) < 65 || b[0] != 1 {
		return nil
	}
	return &evmSent{hash: base58.Encode(b[1:65]), raw: raw, nonce: until, cost: cost}
}

// solReceipt: 0 = not in a block for good yet, 1 = it happened, -1 = it was
// refused; and the slot.
func (e *EthEngine) solReceipt(hash string) (int, int64) {
	slot, err := e.sol.node.doneAt(hash)
	var no *solRefused
	switch {
	case errors.As(err, &no):
		return -1, int64(slot)
	case err != nil || slot == 0:
		return 0, 0
	}
	return 1, int64(slot)
}

// solLost is lost for Solana: a transaction that isn't in a block is sent
// again until it's too old for the network to take.
func (e *EthEngine) solLost(hash string) bool {
	t := e.out.get(hash)
	if t != nil && !t.gone.IsZero() {
		return true
	}
	at, seen := e.looked[hash]
	if seen && time.Since(at) < sendAgainEvery {
		return false
	}
	e.look(hash, time.Now())
	if !seen {
		return false
	}
	if t == nil { // no copy: gone if nobody has heard of it for a good while
		if e.sol.first[hash].IsZero() {
			e.sol.first[hash] = time.Now()
		}
		if time.Since(e.sol.first[hash]) < 5*time.Minute {
			return false
		}
		slot, err := e.sol.node.doneAt(hash)
		return err == nil && slot == 0
	}
	var height uint64
	if e.sol.node.ask("getBlockHeight", &height, map[string]string{"commitment": e.sol.node.level()}) != nil {
		return false
	}
	if height <= t.nonce {
		raw := t.raw[strings.LastIndex(t.raw, ":")+1:]
		e.sol.node.ask("sendTransaction", nil, raw, map[string]any{"encoding": "base64", "skipPreflight": true})
		return false
	}
	// Too old now. It can still have made it at the last moment, and the node
	// that answers next can be behind this one: give that another minute.
	if height <= t.nonce+solBlocksOld {
		return false
	}
	if slot, err := e.sol.node.doneAt(hash); err != nil || slot != 0 {
		return false
	}
	t.gone = time.Now()
	return true
}

// solAddress reads an address typed in for a payment.
func solAddress(s string) (string, error) {
	s = strings.TrimSpace(s)
	a, err := parseSolAddr(s)
	switch {
	case s == "":
		return "", userErr("Type the address to send to.")
	case strings.HasPrefix(s, "0x"):
		return "", userErr("That's an Ethereum address. A Solana address has no 0x in front.")
	case err != nil:
		return "", userErr("That isn't a Solana address. Check that you copied all of it.")
	case !solOnCurve(a):
		return "", userErr("That address belongs to a program, not to somebody's wallet, so your wallet won't send there.")
	}
	return a.String(), nil
}

// solSendTo quotes or sends a payment (bal: what's free to spend, in wei).
func (w *Wallet) solSendTo(we *wEth, to string, bal *big.Int, r SendReq, send bool) (SendQuote, error) {
	const t = "SOL"
	fee, have := solUnits(solSignFee), fromWei(bal)
	q := SendQuote{Chain: r.Chain, Address: to, Who: r.who, pay: r.pay, Kind: "address", Fee: fee,
		Note: "Network fee: " + fmtCoin(fee, t)}
	keep := int64(0)
	if w.solOpen() {
		keep = solUnits(solKeep)
		q.Warn = fmt.Sprintf("Your vault is open, so %s stays in your wallet for the fees of leaving it alone if you ever need to.", fmtCoin(keep, t))
	}
	q.Most = max(0, have-fee-keep)
	q.Sats = r.Sats
	if r.All {
		q.Sats = q.Most
	}
	least := solUnits(solEmptyRent)
	q.Total, q.Left = q.Sats+fee, max(0, have-q.Sats-fee)
	there, err := we.c.balanceOf(to)
	switch {
	case err != nil:
		return SendQuote{}, userErr("Couldn't ask the Solana node about that address: %v", err)
	case q.Most <= 0:
		return SendQuote{}, userErr("Your wallet holds %s, which doesn't cover the network fee%s.", fmtCoin(have, t), map[bool]string{true: " and what's kept back for your vault", false: ""}[keep > 0])
	case q.Sats > q.Most:
		return SendQuote{}, userErr("You can send at most %s: the network fee comes out of your wallet too.", fmtCoin(q.Most, t))
	case there.Sign() == 0 && q.Sats < least:
		return SendQuote{}, userErr("That address is empty, and Solana wants a little in every address that's used: send %s or more.", fmtCoin(least, t))
	case q.Left > 0 && q.Left < least:
		return SendQuote{}, userErr("That would leave %s in your wallet. Solana wants a little in every address that isn't empty: leave %s or more, or press Max to send it all.", fmtCoin(q.Left, t), fmtCoin(least, t))
	}
	if !send {
		return q, nil
	}
	value := toWei(q.Sats)
	if r.All && keep == 0 { // to the last lamport: a rest that small isn't allowed
		value = new(big.Int).Sub(bal, lamportsWei(solSignFee))
	}
	return w.evmPay(we, q, map[string]string{"from": we.addr, "to": to, "value": "0x" + value.Text(16)})
}

// ------------------------------------------------------------------ after a vault closed

// solTidy looks at the wallet's own vaults that are over: pays whoever hasn't
// been, and, one exit window later, takes the account away, which gives the
// SOL it had to hold back to the user.
func (e *EthEngine) solTidy(me string) {
	every := 5 * time.Minute
	if !e.public {
		every = 5 * time.Second
	}
	if e.contract == "" || time.Since(e.sol.tidy) < every {
		return
	}
	e.sol.tidy = time.Now()
	vaults, err := e.solOwned(map[int]string{8: me})
	p, err2 := e.solProgram()
	if err != nil || err2 != nil {
		return
	}
	_, now := e.solNow()
	for at, v := range vaults {
		var ways [][]solStep
		label := "Payout from a closed vault"
		switch {
		case v.Status == 0:
			continue
		case !v.UserPaid && !v.ExchPaid:
			own := e.solOwn(p, v, v.UserAmount)
			ways = [][]solStep{append(own, p.pay(at, v.User), p.pay(at, v.Exchange)), append(own, p.pay(at, v.User)), {p.pay(at, v.Exchange)}}
		case !v.UserPaid:
			ways = [][]solStep{append(e.solOwn(p, v, v.UserAmount), p.pay(at, v.User))}
		case !v.ExchPaid:
			ways = [][]solStep{{p.pay(at, v.Exchange)}}
		case uint64(now) >= v.Ended+v.ExitDelay:
			label = "Closed vault's account removed"
			ways = [][]solStep{{p.remove(at, v.User)}}
		default:
			continue
		}
		if e.solBusy(at) {
			continue
		}
		e.send(me, nil, solData(ways...), &TxInfo{Label: label}, "sent", "refused")
	}
}

// solBusy: a transaction of ours about this vault is still on its way.
func (e *EthEngine) solBusy(at solAddr) bool {
	for _, t := range e.out.from(0) {
		if !t.gone.IsZero() {
			continue
		}
		b, _ := base64.StdEncoding.DecodeString(t.raw[strings.LastIndex(t.raw, ":")+1:])
		if tx, err := readSolTx(b); err == nil {
			for _, k := range tx.keys {
				if k == at {
					return true
				}
			}
		}
	}
	return false
}
