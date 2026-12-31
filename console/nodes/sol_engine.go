package nodes

// Solana for the separate programs and the browser wallet.
//
// A Solana vault follows the same steps as one on Ethereum: the exchange
// proposes a split, the wallet signs it, then the exchange does; during an
// exit only a newer state counts. So SOL is one more coin in x.evm and w.evm,
// and this file is what an EthEngine does differently when sol is set: other
// addresses, signatures and transactions (nodes/sol.go has those), and the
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

	"castlekeep-console/basics"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcutil/base58"
)

var (
	solClockAt = MustSolAddr("SysvarC1ock11111111111111111111111111111111")
	solSysvars = MustSolAddr("Sysvar1111111111111111111111111111111111111")
)

// SolChain is what Solana looks like in a list of coins.
func SolChain() evmChain {
	return evmChain{ID: basics.SolID, Name: "Solana", Ticker: "SOL", BlockSecs: 1, Price: 150, Color: "#9945FF", Badge: "S",
		Network: "devnet", RPC: "https://api.devnet.solana.com", Explorer: "https://explorer.solana.com"}
}

type solBack struct {
	Node  *SolNode
	Sim   *SolSim              // tests: the stand-in chain behind node
	first map[string]time.Time // when solLost first looked for a transaction it has no copy of
	Tidy  time.Time            // when solTidy last looked

	netMu  sync.Mutex // public networks: which one the node is on (solNet)
	netOK  bool
	netBad error
	netAt  time.Time

	Sent map[string]time.Time // public networks: what puts the program there and isn't done yet (solDeploy)
	note string
}

// SolLight is NewEthLight for Solana.
func SolLight(ep EthEndpoint) *EthEngine {
	e := NewEthLight(ep)
	e.USDContract = ep.USDContract
	e.Sol = &solBack{Node: &SolNode{URL: ep.URL, final: ep.Public}, first: map[string]time.Time{}}
	e.Sol.Node.Via = func(method string, params []any) (json.RawMessage, error) {
		if err := e.SolNet(); err != nil {
			return nil, err
		}
		return e.Call(method, params...)
	}
	return e
}

// LightFor is a light engine for a coin on one of these networks.
func LightFor(chain string, ep EthEndpoint) *EthEngine {
	if IsSol(chain) {
		return SolLight(ep)
	}
	return NewEthLight(ep)
}

func (e *EthEngine) SolProgram() (SolProgram, error) {
	a, err := ParseSolAddr(e.Contract)
	return SolProgram{a, e.Dollars}, err
}

// solPer is how many of the smallest parts of its coin make one of our units:
// lamports, or for dollars parts of the token.
func (e *EthEngine) solPer() uint64 {
	if e.Dollars {
		return 1
	}
	return basics.LamportsPerUnit
}

// ------------------------------------------------------------------ keys, numbers

// solKeyOf is the Solana key that goes with a saved secret.
func solKeyOf(k *btcec.PrivateKey) ed25519.PrivateKey {
	seed := sha256.Sum256(append([]byte("castlekeep-solana-key"), k.Serialize()...))
	return ed25519.NewKeyFromSeed(seed[:])
}

func SolVaultID(at SolAddr, opened uint64) *big.Int {
	return new(big.Int).SetBytes(append(append([]byte{}, at[:]...), binary.BigEndian.AppendUint64(nil, opened)...))
}

func SolVaultOf(id *big.Int) (at SolAddr, opened uint64) {
	if id == nil || id.BitLen() > 320 || id.Sign() < 0 {
		return SolAddr{}, 0
	}
	b := id.FillBytes(make([]byte, 40))
	copy(at[:], b)
	return at, binary.BigEndian.Uint64(b[32:])
}

// VaultName is a vault's number for people to read.
func VaultName(id *big.Int) string {
	if id.BitLen() <= 256 {
		return id.String()
	}
	at, _ := SolVaultOf(id)
	s := at.String()
	return s[:4] + "…" + s[len(s)-4:]
}

// VaultLabel is VaultName for a vault's name in a message or a file.
func VaultLabel(chain, key string) string {
	if !IsSol(chain) {
		return key
	}
	if id, ok := VaultNumber(chain, key); ok {
		return VaultName(id)
	}
	return key
}

// Numbered: the vault's number is complete, so signatures can be made for it.
func (e *EthEngine) Numbered(id *big.Int) bool {
	if e.Sol == nil {
		return true
	}
	_, opened := SolVaultOf(id)
	return opened != 0
}

// AddrOf is a key's address on this engine's network.
func (e *EthEngine) AddrOf(k *btcec.PrivateKey) string {
	if e.Sol != nil {
		return SolAddrOf(solKeyOf(k)).String()
	}
	return EthAddress(k)
}

// AddrOK says whether this could be an address here.
func (e *EthEngine) AddrOK(a string) bool {
	if e.Sol != nil {
		_, err := ParseSolAddr(a)
		return err == nil
	}
	return basics.IsEVMAddr(a)
}

// SolSaid is what both sides sign for a state, or to settle (tag says which).
func (e *EthEngine) SolSaid(tag string, id *big.Int, nonce, user int64) []byte {
	at, opened := SolVaultOf(id)
	if opened == 0 || nonce < 0 || user < 0 {
		return nil
	}
	if tag == ForSettle {
		return SolSettleMsg(at, opened, uint64(nonce), uint64(user)*e.solPer())
	}
	return SolStateMsg(at, opened, uint64(nonce), uint64(user)*e.solPer())
}

// SignFor signs a state or settle message with an ordinary key.
func (e *EthEngine) SignFor(k *btcec.PrivateKey, tag string, id *big.Int, nonce, user int64) ([]byte, error) {
	if e.Sol == nil {
		return SignDigest(k, e.Digest(tag, id, nonce, user)), nil
	}
	m := e.SolSaid(tag, id, nonce, user)
	if m == nil {
		return nil, basics.UserErr("The vault's deposit isn't in a block yet, so nothing can be signed for it.")
	}
	return ed25519.Sign(solKeyOf(k), m), nil
}

// SignClaim signs that a vault belongs to an account at the exchange
// (ClaimDigest, nodes/evm_client.go).
func (e *EthEngine) SignClaim(k *btcec.PrivateKey, id *big.Int, account string) []byte {
	d := ClaimDigest(e.ChainID, e.Contract, id.String(), account)
	if e.Sol != nil {
		return ed25519.Sign(solKeyOf(k), append([]byte("castlekeep-claim"), d...))
	}
	return SignDigest(k, d)
}

// ------------------------------------------------------------------ reading

func SolUnits(lamports uint64) int64 { return int64(lamports / basics.LamportsPerUnit) }

func LamportsWei(l uint64) *big.Int {
	return new(big.Int).Mul(new(big.Int).SetUint64(l), big.NewInt(basics.WeiPerLamport))
}

// solVaultNow reads a vault's account; nil if this vault isn't there. gone:
// it was there once, and isn't any more.
func (e *EthEngine) solVaultNow(id *big.Int) (v *SolVault, gone bool, err error) {
	p, err := e.SolProgram()
	if err != nil {
		return nil, false, err
	}
	at, opened := SolVaultOf(id)
	v, slot, err := e.Sol.Node.vaultAt(p.Addr, at)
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

func (e *EthEngine) SolReadVault(id *big.Int) (EthChainVault, error) {
	v, gone, err := e.solVaultNow(id)
	if err != nil {
		return EthChainVault{}, errors.New("couldn't read the vault")
	}
	if v == nil {
		return EthChainVault{Closed: gone, Gone: gone}, nil
	}
	if v.Amount > 1<<62 { // (nobody has that much; it wouldn't fit in the numbers here)
		return EthChainVault{}, errors.New("that vault holds more than can be true")
	}
	units := func(n uint64) int64 { return int64(n / e.solPer()) }
	return EthChainVault{User: v.User.String(), Exchange: v.Exchange.String(), Amount: units(v.Amount), UserDep: units(v.UserDep),
		ExchDep: units(v.ExchDep), ExitDelay: int64(v.ExitDelay), ExitStart: int64(v.ExitStart), BestNonce: int64(v.Nonce),
		BestUser: units(v.UserAmount), HasBest: v.HasState, Closed: v.Status != 0}, nil
}

// solNow is the chain's own clock, the one the vault program goes by.
func (e *EthEngine) solNow() (slot uint64, unix int64) {
	d, _, err := e.Sol.Node.Data(solSysvars, solClockAt)
	if err != nil || len(d) < 40 {
		return 0, 0
	}
	return binary.LittleEndian.Uint64(d), int64(binary.LittleEndian.Uint64(d[32:]))
}

func (e *EthEngine) solBalance(addr string) (*big.Int, error) {
	a, err := ParseSolAddr(addr)
	if err != nil {
		return nil, err
	}
	l, err := e.Sol.Node.Balance(a)
	return LamportsWei(l), err
}

// solDone takes what's in a block by now off the list of waiting ones: the
// balance, read after this, has it already.
func (e *EthEngine) solDone() {
	for _, t := range e.Out.From(0) {
		if t.gone.IsZero() {
			e.Receipt(t.Hash)
		}
	}
}

// SolFree is the balance less what this program's own transactions that
// aren't in a block yet will take.
func (e *EthEngine) SolFree(addr string) (*big.Int, error) {
	e.solDone()
	bal, err := e.solBalance(addr)
	if err != nil {
		return nil, err
	}
	left := new(big.Int).Set(bal)
	for _, t := range e.Out.From(0) {
		if t.gone.IsZero() {
			left.Sub(left, t.Cost)
		}
	}
	if left.Sign() < 0 {
		left.SetInt64(0)
	}
	return left, nil
}

// SolOwned lists the vaults with this address as the user's (at 8) or the
// exchange's (at 40).
func (e *EthEngine) SolOwned(match map[int]string) (map[SolAddr]*SolVault, error) {
	p, err := e.SolProgram()
	if err != nil {
		return nil, err
	}
	filters := []any{map[string]int{"dataSize": basics.SolVaultLen}}
	for at, addr := range match {
		filters = append(filters, map[string]any{"memcmp": map[string]any{"offset": at, "bytes": addr}})
	}
	var r []struct {
		Pubkey  string
		Account struct{ Data []string }
	}
	err = e.Sol.Node.Ask("getProgramAccounts", &r, p.Addr.String(),
		map[string]any{"commitment": e.Sol.Node.Level(), "encoding": "base64", "filters": filters})
	if err != nil {
		return nil, err
	}
	out := map[SolAddr]*SolVault{}
	for _, a := range r {
		at, err := ParseSolAddr(a.Pubkey)
		if err != nil || len(a.Account.Data) == 0 {
			continue
		}
		d, err := base64.StdEncoding.DecodeString(a.Account.Data[0])
		if err != nil {
			continue
		}
		if v, err := ParseSolVault(d); err == nil {
			out[at] = v
		}
	}
	return out, nil
}

// ------------------------------------------------------------------ the program

var (
	solLoader = MustSolAddr("BPFLoaderUpgradeab1e11111111111111111111111")
)

// solCode says whether the program at addr is exactly the one built into this
// version, and nobody can change it any more. An error: the node didn't say.
func (e *EthEngine) solCode(addr string) (bool, error) {
	at, err := ParseSolAddr(addr)
	if err != nil {
		return false, nil
	}
	code := e.solBin()
	if !e.Public && at == e.solStandIn() {
		return true, nil // the stand-in chain (nodes/sol_sim.go)
	}
	n := e.Sol.Node
	d, _, err := n.Data(solLoader, at)
	if err != nil || len(d) != 36 || binary.LittleEndian.Uint32(d) != 2 { // (2: a program, which says where its code is)
		return false, quietOnly(err)
	}
	copy(at[:], d[4:])
	d, _, err = n.Data(solLoader, at)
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
	if NodeQuiet(err) {
		return err
	}
	return nil
}

// CanRead is an error if the node doesn't answer questions about an address.
func (e *EthEngine) CanRead(addr string) error {
	if e.Sol != nil {
		_, err := e.solCode(addr)
		return err
	}
	_, err := e.CallStr("eth_getCode", addr, "latest")
	return err
}

// ------------------------------------------------------------------ the steps

// solPlan is what sendRaw gets as data: the steps of one transaction, or a
// few ways to do it, best first. The next one is tried when Solana refuses
// one because a payout would leave too little in somebody's account.
type solPlan [][]solPlanStep

type solPlanStep struct {
	Program SolAddr
	Accts   []solPlanAcct
	Data    []byte
}

type solPlanAcct struct {
	Addr          SolAddr
	Signs, Writes bool
}

func SolData(ways ...[]SolStep) string {
	var p solPlan
	for _, w := range ways {
		steps := []solPlanStep{}
		for _, s := range w {
			st := solPlanStep{Program: s.Program, Data: s.Data}
			for _, a := range s.Accts {
				st.Accts = append(st.Accts, solPlanAcct{a.Addr, a.Signs, a.Writes})
			}
			steps = append(steps, st)
		}
		p = append(p, steps)
	}
	b, _ := json.Marshal(p)
	return "sol:" + string(b)
}

func solSteps(data string) (ways [][]SolStep, err error) {
	var p solPlan
	if err := json.Unmarshal([]byte(strings.TrimPrefix(data, "sol:")), &p); err != nil {
		return nil, err
	}
	for _, w := range p {
		var steps []SolStep
		for _, s := range w {
			st := SolStep{Program: s.Program, Data: s.Data}
			for _, a := range s.Accts {
				st.Accts = append(st.Accts, SolAcct{a.Addr, a.Signs, a.Writes})
			}
			steps = append(steps, st)
		}
		ways = append(ways, steps)
	}
	return ways, nil
}

// OpenVault makes the number of a new vault, and what to send to open it. (On
// Ethereum the number is a guess until the deposit is in a block.)
func (e *EthEngine) OpenVault(k *btcec.PrivateKey, exch string, delay, sats int64) (id, value *big.Int, data string, err error) {
	if e.Sol == nil {
		b, err := e.EthCall(Calldata("nextId()"))
		if err != nil || len(b) < 32 {
			return nil, nil, "", errors.New("couldn't read the contract")
		}
		id = new(big.Int).SetBytes(b[:32])
		if e.Dollars {
			data, err = e.OpenUSD(k, exch, delay, sats)
			return id, nil, data, err
		}
		return id, ToWei(sats), Calldata("open(address,uint64)", WordAddr(exch), WordU(delay)), nil
	}
	p, err := e.SolProgram()
	if err != nil {
		return nil, nil, "", err
	}
	x, err := ParseSolAddr(exch)
	if err != nil {
		return nil, nil, "", err
	}
	num, me := binary.LittleEndian.Uint64(basics.Random(8)), SolAddrOf(solKeyOf(k))
	if e.Dollars {
		data, err = e.solOpenDollars(p, me, x, num, delay, sats)
		return SolVaultID(SolVaultAddr(p.Addr, me, x, num), 0), nil, data, err
	}
	left, err := e.SolFree(me.String())
	if err != nil {
		return nil, nil, "", err
	}
	if room := FromWei(left) - SolUnits(basics.SolVaultRent+basics.SolKeep); sats > room {
		return nil, nil, "", basics.UserErr("You can lock at most %s: the vault's account can take up to %s until the vault is closed, and %s stays in your wallet for network fees, so you can always get out alone.",
			basics.FmtCoin(max(0, room), "SOL"), basics.FmtCoin(SolUnits(basics.SolVaultRent), "SOL"), basics.FmtCoin(SolUnits(basics.SolKeep), "SOL"))
	}
	st := p.Open(me, x, num, time.Duration(delay)*time.Second, uint64(sats)*basics.LamportsPerUnit)
	return SolVaultID(SolVaultAddr(p.Addr, me, x, num), 0), new(big.Int).Add(ToWei(sats), LamportsWei(basics.SolVaultRent)), SolData([]SolStep{st}), nil
}

// FundCall is the exchange adding coins to a vault.
func (e *EthEngine) FundCall(from string, id *big.Int, sats int64) (value *big.Int, data string) {
	switch {
	case e.Sol != nil:
		p, _ := e.SolProgram()
		me, err := ParseSolAddr(from)
		if err != nil {
			return nil, SolData()
		}
		if at, _ := SolVaultOf(id); e.Dollars {
			return nil, SolData([]SolStep{p.Fund(me, at, uint64(sats))})
		} else {
			return ToWei(sats), SolData([]SolStep{p.Fund(me, at, uint64(sats)*basics.LamportsPerUnit)})
		}
	case e.Dollars:
		return nil, Calldata("fund(uint256,uint256)", WordInt(id), WordInt(ToWei(sats)))
	}
	return ToWei(sats), Calldata("fund(uint256)", WordInt(id))
}

// ExitCall asks to leave.
func (e *EthEngine) ExitCall(from string, id *big.Int) string {
	if e.Sol == nil {
		return Calldata("requestExit(uint256)", WordInt(id))
	}
	p, _ := e.SolProgram()
	me, err := ParseSolAddr(from)
	if err != nil {
		return SolData()
	}
	at, _ := SolVaultOf(id)
	return SolData([]SolStep{p.Exit(me, at)})
}

// FinalizeCall pays out after the window.
func (e *EthEngine) FinalizeCall(id *big.Int) string {
	if e.Sol == nil {
		return Calldata("finalize(uint256)", WordInt(id))
	}
	at, _ := SolVaultOf(id)
	p, _ := e.SolProgram()
	return e.solAndPay(id, -1, func(v *SolVault) []SolStep { return []SolStep{p.Finalize(at)} })
}

// solAndPay is a closing step followed by both payouts, or by fewer if
// somebody's account can't take its part yet (solTidy tries that again). user
// is the user's part, -1: what the vault says.
func (e *EthEngine) solAndPay(id *big.Int, user int64, first func(v *SolVault) []SolStep) string {
	v, _, err := e.solVaultNow(id)
	p, err2 := e.SolProgram()
	if err != nil || err2 != nil || v == nil {
		return SolData()
	}
	at, _ := SolVaultOf(id)
	u, x := p.Pay(at, v.User), p.Pay(at, v.Exchange)
	part := v.UserDep
	if user >= 0 {
		part = uint64(user) * e.solPer()
	} else if v.HasState {
		part = v.UserAmount
	}
	own := e.solOwn(p, v, part)
	with := func(more ...SolStep) []SolStep {
		if len(more) > 0 { // (the signature check has to stay right before its step)
			more = append(append([]SolStep{}, own...), more...)
		}
		return append(first(v), more...)
	}
	return SolData(with(u, x), with(u), with(x), with())
}

// solSettleData is settle(), with both signatures on the settle message.
func (e *EthEngine) solSettleData(id *big.Int, nonce, user int64, us, xs []byte) string {
	at, _ := SolVaultOf(id)
	p, _ := e.SolProgram()
	m := e.SolSaid(ForSettle, id, nonce, user)
	if m == nil || len(us) != 64 || len(xs) != 64 {
		return SolData()
	}
	return e.solAndPay(id, user, func(v *SolVault) []SolStep {
		return []SolStep{SolBothSigned(v.User, v.Exchange, us, xs, m), p.Settle(at, uint64(nonce), uint64(user)*e.solPer())}
	})
}

// SubmitFor is the data to submit a state during an exit.
func (e *EthEngine) SubmitFor(pq bool, id *big.Int, index int, user int64, us, xs []byte) string {
	if e.Sol == nil {
		if pq {
			return PQSubmitCall(id, int64(index), user, us, xs)
		}
		return submitData(id, int64(index), user, us, xs)
	}
	v, _, err := e.solVaultNow(id)
	p, err2 := e.SolProgram()
	m := e.SolSaid(ForState, id, int64(index), user)
	if err != nil || err2 != nil || v == nil || m == nil || len(us) != 64 || len(xs) != 64 {
		return SolData()
	}
	at, _ := SolVaultOf(id)
	return SolData([]SolStep{SolBothSigned(v.User, v.Exchange, us, xs, m),
		p.Submit(at, uint64(index), uint64(user)*e.solPer())})
}

// ------------------------------------------------------------------ sending

func solTransfer(from, to SolAddr, lamports uint64) SolStep {
	return SolStep{Program: SolSystem, Accts: []SolAcct{{from, true, true}, {to, false, true}}, Data: append([]byte{2, 0, 0, 0}, Le64(lamports)...)}
}

// solFeeOf is the network's fee for a transaction signed by one key.
func solFeeOf(steps []SolStep) uint64 {
	n := 1
	for _, s := range steps {
		if s.Program == solEd25519 && len(s.Data) > 0 {
			n += int(s.Data[0])
		}
	}
	return uint64(n) * basics.SolSignFee
}

// solSend is sendSigned for Solana.
func (e *EthEngine) solSend(tx map[string]string, key *btcec.PrivateKey, before func(hash string) error) (string, error) {
	k := solKeyOf(key)
	value := new(big.Int).Quo(HexBig(tx["value"]), big.NewInt(basics.WeiPerLamport)).Uint64()
	var ways [][]SolStep
	if tx["data"] == "" {
		to, err := ParseSolAddr(tx["to"])
		if err != nil {
			return "", err
		}
		if tx["to"] == e.Contract {
			return "", errors.New("coins sent to the program itself would be lost")
		}
		ways = [][]SolStep{{solTransfer(SolAddrOf(k), to, value)}}
	} else {
		var err error
		if ways, err = solSteps(tx["data"]); err != nil {
			return "", err
		}
	}
	err := error(basics.UserErr("Couldn't read the vault from the network just now. Try again in a moment."))
	for _, steps := range ways {
		var hash string
		if hash, err = e.solSendOne(steps, k, value, before); err == nil || !solPayout(err) {
			return hash, err
		}
	}
	return "", err
}

func (e *EthEngine) solSendOne(steps []SolStep, k ed25519.PrivateKey, value uint64, before func(hash string) error) (string, error) {
	from := SolAddrOf(k).String()
	cost := LamportsWei(value + solFeeOf(steps) + e.solHolds(steps))
	if left, err := e.SolFree(from); err != nil {
		return "", err
	} else if left.Cmp(cost) < 0 {
		bal, err := e.solBalance(from)
		if err != nil {
			return "", err
		}
		if bal.Cmp(cost) >= 0 {
			return "", ErrPromised
		}
		return "", basics.UserErr("This needs %s with the network's fee, and there's %s.", basics.FmtCoin(FromWei(cost)+1, "SOL"), basics.FmtCoin(FromWei(bal), "SOL"))
	}
	block, until, err := e.Sol.Node.blockUntil()
	if err != nil {
		return "", err
	}
	raw, id, err := SolSign(block, steps, k)
	if err != nil {
		return "", err
	}
	t := &evmSent{Hash: id, Raw: fmt.Sprintf("sol:%d:%s:%s", until, cost, base64.StdEncoding.EncodeToString(raw)), nonce: until, Cost: cost}
	e.Out.Keep(t)
	if before != nil {
		if err := before(id); err != nil {
			e.Out.Drop(id)
			return "", err
		}
	}
	err = e.Sol.Node.Ask("sendTransaction", nil, base64.StdEncoding.EncodeToString(raw),
		map[string]string{"encoding": "base64", "preflightCommitment": "confirmed"})
	if NodeQuiet(err) {
		return id, err
	}
	if err != nil && !strings.Contains(err.Error(), "AlreadyProcessed") {
		e.Out.Drop(id)
		return "", err
	}
	e.Reads().forget()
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
	return &evmSent{Hash: base58.Encode(b[1:65]), Raw: raw, nonce: until, Cost: cost}
}

// solReceipt: 0 = not in a block for good yet, 1 = it happened, -1 = it was
// refused; and the slot.
func (e *EthEngine) solReceipt(hash string) (int, int64) {
	slot, err := e.Sol.Node.doneAt(hash)
	var no *SolRefused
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
	t := e.Out.Get(hash)
	if t != nil && !t.gone.IsZero() {
		return true
	}
	at, seen := e.looked[hash]
	if seen && time.Since(at) < SendAgainEvery {
		return false
	}
	e.Look(hash, time.Now())
	if !seen {
		return false
	}
	if t == nil { // no copy: gone if nobody has heard of it for a good while
		if e.Sol.first[hash].IsZero() {
			e.Sol.first[hash] = time.Now()
		}
		if time.Since(e.Sol.first[hash]) < 5*time.Minute {
			return false
		}
		slot, err := e.Sol.Node.doneAt(hash)
		return err == nil && slot == 0
	}
	var height uint64
	if e.Sol.Node.Ask("getBlockHeight", &height, map[string]string{"commitment": e.Sol.Node.Level()}) != nil {
		return false
	}
	if height <= t.nonce {
		raw := t.Raw[strings.LastIndex(t.Raw, ":")+1:]
		e.Sol.Node.Ask("sendTransaction", nil, raw, map[string]any{"encoding": "base64", "skipPreflight": true})
		return false
	}
	// Too old now. It can still have made it at the last moment, and the node
	// that answers next can be behind this one: give that another minute.
	if height <= t.nonce+SolBlocksOld {
		return false
	}
	if slot, err := e.Sol.Node.doneAt(hash); err != nil || slot != 0 {
		return false
	}
	t.gone = time.Now()
	return true
}

// SolAddress reads an address typed in for a payment.
func SolAddress(s string) (string, error) {
	s = strings.TrimSpace(s)
	a, err := ParseSolAddr(s)
	switch {
	case s == "":
		return "", basics.UserErr("Type the address to send to.")
	case strings.HasPrefix(s, "0x"):
		return "", basics.UserErr("That's an Ethereum address. A Solana address has no 0x in front.")
	case err != nil:
		return "", basics.UserErr("That isn't a Solana address. Check that you copied all of it.")
	case !solOnCurve(a):
		return "", basics.UserErr("That address belongs to a program, not to somebody's wallet, so your wallet won't send there.")
	}
	return a.String(), nil
}

// ------------------------------------------------------------------ after a vault closed

// SolTidy looks at the wallet's own vaults that are over: pays whoever hasn't
// been, and, one exit window later, takes the account away, which gives the
// SOL it had to hold back to the user.
func (e *EthEngine) SolTidy(me string) {
	every := 5 * time.Minute
	if !e.Public {
		every = 5 * time.Second
	}
	if e.Contract == "" || time.Since(e.Sol.Tidy) < every {
		return
	}
	e.Sol.Tidy = time.Now()
	vaults, err := e.SolOwned(map[int]string{8: me})
	p, err2 := e.SolProgram()
	if err != nil || err2 != nil {
		return
	}
	_, now := e.solNow()
	for at, v := range vaults {
		var ways [][]SolStep
		label := "Payout from a closed vault"
		switch {
		case v.Status == 0:
			continue
		case !v.UserPaid && !v.ExchPaid:
			own := e.solOwn(p, v, v.UserAmount)
			ways = [][]SolStep{append(own, p.Pay(at, v.User), p.Pay(at, v.Exchange)), append(own, p.Pay(at, v.User)), {p.Pay(at, v.Exchange)}}
		case !v.UserPaid:
			ways = [][]SolStep{append(e.solOwn(p, v, v.UserAmount), p.Pay(at, v.User))}
		case !v.ExchPaid:
			ways = [][]SolStep{{p.Pay(at, v.Exchange)}}
		case uint64(now) >= v.Ended+v.ExitDelay:
			label = "Closed vault's account removed"
			ways = [][]SolStep{{p.Remove(at, v.User)}}
		default:
			continue
		}
		if e.solBusy(at) {
			continue
		}
		e.Send(me, nil, SolData(ways...), &talk.TxInfo{Label: label}, "sent", "refused")
	}
}

// solBusy: a transaction of ours about this vault is still on its way.
func (e *EthEngine) solBusy(at SolAddr) bool {
	for _, t := range e.Out.From(0) {
		if !t.gone.IsZero() {
			continue
		}
		b, _ := base64.StdEncoding.DecodeString(t.Raw[strings.LastIndex(t.Raw, ":")+1:])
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

// SolPaid is how much a transaction that went through paid an address, in SOL
// or, on the dollar engine, in dollars.
func (e *EthEngine) SolPaid(id, addr string) (int64, error) {
	var r *struct{ Transaction []string }
	if err := e.Sol.Node.Ask("getTransaction", &r, id, map[string]any{"encoding": "base64", "commitment": "confirmed", "maxSupportedTransactionVersion": 0}); err != nil {
		return 0, err
	}
	if r == nil || len(r.Transaction) == 0 {
		return 0, ErrQuiet
	}
	raw, err := base64.StdEncoding.DecodeString(r.Transaction[0])
	if err != nil {
		return 0, err
	}
	t, err := readSolTx(raw)
	if err != nil || t.id != id {
		return 0, nil // not one a Castlekeep wallet makes
	}
	me, err := ParseSolAddr(addr)
	if err != nil {
		return 0, err
	}
	program, head := SolSystem, []byte{2, 0, 0, 0} // System: transfer
	if e.Dollars {
		p, err := e.SolProgram()
		if err != nil {
			return 0, err
		}
		program, head, me = SolToken, []byte{3}, p.DollarsOf(me) // Token: transfer
	}
	var units uint64
	for _, s := range t.steps {
		if s.program >= len(t.keys) || t.keys[s.program] != program || len(s.accts) < 2 || s.accts[1] >= len(t.keys) || t.keys[s.accts[1]] != me ||
			len(s.data) != len(head)+8 || string(s.data[:len(head)]) != string(head) {
			continue
		}
		if n := units + binary.LittleEndian.Uint64(s.data[len(head):]); n >= units && n < 1<<62 {
			units = n
		}
	}
	if e.Dollars {
		return int64(units), nil
	}
	return FromWei(LamportsWei(units)), nil
}
