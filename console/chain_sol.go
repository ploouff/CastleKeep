package main

// Solana: talking to a node and to the vault program
// (solana/programs/castlevault, built into contract/CastleVaultSOL.so).
// Only what's needed for vaults: addresses, transactions, a few questions to
// a node, and the program's steps and messages. Nothing else in Castlekeep
// uses it yet. Test networks only. Not audited.
//
// How Solana differs from the EVM chains:
//   - An address is an Ed25519 public key (written in base58). A vault's
//     address has no key: it's made from the program's address, the user, the
//     exchange and a number (solProgramAddress).
//   - A transaction names every account it touches, and is only good for a
//     minute or so after the block it mentions.
//   - Amounts are in lamports, 1e9 to a SOL: one of our units is 10 lamports.

import (
	"bytes"
	http "castlekeep-console/nethttp"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcutil/base58"
)

//go:embed contract/CastleVaultSOL.so
var castleVaultSOL []byte

const (
	lamportsPerUnit = 10 // 1e9 lamports and 1e8 units to a SOL
	solVaultLen     = 156
	solTxMost       = 1232 // bytes in a transaction, at most
)

// solAddr is an address: a public key, or a program's or vault's.
type solAddr [32]byte

func (a solAddr) String() string { return base58.Encode(a[:]) }

func parseSolAddr(s string) (solAddr, error) {
	var a solAddr
	b := base58.Decode(s)
	if len(b) != len(a) {
		return a, userErr("%q isn't a Solana address.", s)
	}
	copy(a[:], b)
	return a, nil
}

func mustSolAddr(s string) solAddr {
	a, err := parseSolAddr(s)
	if err != nil {
		panic(err)
	}
	return a
}

var (
	solSystem  = solAddr{} // the system program
	solEd25519 = mustSolAddr("Ed25519SigVerify111111111111111111111111111")
	solIxList  = mustSolAddr("Sysvar1nstructions1111111111111111111111111")
)

func solAddrOf(k ed25519.PrivateKey) (a solAddr) {
	copy(a[:], k.Public().(ed25519.PublicKey))
	return a
}

// ---------------------------------------------------------------- addresses

var (
	edP  = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 255), big.NewInt(19))
	edD  = new(big.Int).Mod(new(big.Int).Mul(big.NewInt(-121665), new(big.Int).ModInverse(big.NewInt(121666), edP)), edP)
	one  = big.NewInt(1)
	half = new(big.Int).Rsh(new(big.Int).Sub(edP, big.NewInt(1)), 1)
)

// solOnCurve says whether somebody could have a private key for this address:
// whether its y has an x on the curve, x² = (y²-1)/(dy²+1).
func solOnCurve(a [32]byte) bool {
	be := make([]byte, 32)
	for i, b := range a {
		be[31-i] = b
	}
	be[0] &= 0x7f // (the top bit is x's sign)
	y := new(big.Int).SetBytes(be)
	yy := y.Mul(y, y).Mod(y, edP)
	u := new(big.Int).Sub(yy, one)
	v := new(big.Int).Mul(edD, yy)
	v.Add(v, one).Mod(v, edP)
	// u/v is a square exactly when u*v is.
	uv := u.Mul(u, v).Mod(u, edP)
	return uv.Sign() == 0 || new(big.Int).Exp(uv, half, edP).Cmp(one) == 0
}

// solProgramAddress is an address made from seeds that only the program can
// use: the first one, from 255 down, that nobody can have a key for.
func solProgramAddress(program solAddr, seeds ...[]byte) (solAddr, byte) {
	for bump := 255; bump > 0; bump-- {
		h := sha256.New()
		for _, s := range seeds {
			h.Write(s)
		}
		h.Write([]byte{byte(bump)})
		h.Write(program[:])
		h.Write([]byte("ProgramDerivedAddress"))
		var a solAddr
		if h.Sum(a[:0]); !solOnCurve(a) {
			return a, byte(bump)
		}
	}
	panic("no address for these seeds") // (about one in 2^255)
}

// solVaultAddr is where the user's vault with this number is.
func solVaultAddr(program, user, exch solAddr, id uint64) solAddr {
	a, _ := solProgramAddress(program, []byte("vault"), user[:], exch[:], le64(id))
	return a
}

func le64(ns ...uint64) (b []byte) {
	for _, n := range ns {
		b = binary.LittleEndian.AppendUint64(b, n)
	}
	return b
}

// ------------------------------------------------------------- transactions

// solAcct is an account a step touches.
type solAcct struct {
	addr          solAddr
	signs, writes bool
}

// solStep is one instruction of a transaction.
type solStep struct {
	program solAddr
	accts   []solAcct
	data    []byte
}

// solCount writes a length the way Solana does: 7 bits a byte, lowest first.
func solCount(b []byte, n int) []byte {
	for ; n > 0x7f; n >>= 7 {
		b = append(b, byte(n)|0x80)
	}
	return append(b, byte(n))
}

// solMessage lays out a transaction for signing: who pays and signs, every
// account, a recent block and the steps. It also says who has to sign, in order.
func solMessage(payer solAddr, block [32]byte, steps []solStep) ([]byte, []solAddr, error) {
	all := []solAcct{{payer, true, true}}
	at := map[solAddr]int{payer: 0}
	add := func(a solAcct) {
		i, ok := at[a.addr]
		if !ok {
			i = len(all)
			at[a.addr] = i
			all = append(all, solAcct{addr: a.addr})
		}
		all[i].signs = all[i].signs || a.signs
		all[i].writes = all[i].writes || a.writes
	}
	for _, s := range steps {
		for _, a := range s.accts {
			add(a)
		}
		add(solAcct{addr: s.program})
	}
	// Signers first, and in each half the ones that get written to first.
	rank := func(a solAcct) (r int) {
		if !a.signs {
			r = 2
		}
		if !a.writes {
			r++
		}
		return r
	}
	sort.SliceStable(all[1:], func(i, j int) bool { return rank(all[1+i]) < rank(all[1+j]) })
	var head [3]byte // signers, read-only signers, read-only others
	var signers []solAddr
	m := make([]byte, 3, 256)
	m = solCount(m, len(all))
	for i, a := range all {
		at[a.addr] = i
		m = append(m, a.addr[:]...)
		switch rank(a) {
		case 0:
			head[0]++
		case 1:
			head[0]++
			head[1]++
		case 3:
			head[2]++
		}
		if a.signs {
			signers = append(signers, a.addr)
		}
	}
	copy(m, head[:])
	m = append(m, block[:]...)
	m = solCount(m, len(steps))
	for _, s := range steps {
		m = append(m, byte(at[s.program]))
		m = solCount(m, len(s.accts))
		for _, a := range s.accts {
			m = append(m, byte(at[a.addr]))
		}
		m = solCount(m, len(s.data))
		m = append(m, s.data...)
	}
	if size := 1 + 64*len(signers) + len(m); size > solTxMost {
		return nil, nil, fmt.Errorf("the transaction would be %d bytes, Solana takes %d", size, solTxMost)
	}
	return m, signers, nil
}

// solSign makes the finished transaction. The first key pays the fee. Its
// name on the network is the first signature.
func solSign(block [32]byte, steps []solStep, keys ...ed25519.PrivateKey) (tx []byte, id string, err error) {
	if len(keys) == 0 {
		return nil, "", errors.New("nobody pays for the transaction")
	}
	m, signers, err := solMessage(solAddrOf(keys[0]), block, steps)
	if err != nil {
		return nil, "", err
	}
	tx = solCount(nil, len(signers))
	for i, s := range signers {
		var sig []byte
		for _, k := range keys {
			if solAddrOf(k) == s {
				sig = ed25519.Sign(k, m)
			}
		}
		if sig == nil {
			return nil, "", fmt.Errorf("no key for %s, who has to sign", s)
		}
		if i == 0 {
			id = base58.Encode(sig)
		}
		tx = append(tx, sig...)
	}
	return append(tx, m...), id, nil
}

// --------------------------------------------------------------- the vault

// What a vault's account starts with, in each of the two programs.
const solTag, solTagUSD = "CKVAULT1", "CKUSDVT1"

// solVault is a vault as the program keeps it. Amounts are in lamports, or in
// the smallest part of a dollar the token has (chain_sol_dollars.go).
type solVault struct {
	USD                bool // it holds dollars
	User, Exchange     solAddr
	ID                 uint64
	Opened             uint64 // the slot it was opened in
	Amount             uint64
	UserDep, ExchDep   uint64
	ExitDelay          uint64 // seconds
	ExitStart          uint64 // 0: no exit requested
	Ended              uint64 // 0: open
	Nonce, UserAmount  uint64 // the newest state submitted, or how it ended
	HasState           bool
	Status             byte // 0 open, 1 settled, 2 ended by an exit
	UserPaid, ExchPaid bool
}

// (Whoever asks has checked which program the account belongs to, and each
// only writes its own mark.)
func parseSolVault(d []byte) (*solVault, error) {
	usd := bytes.HasPrefix(d, []byte(solTagUSD))
	if len(d) != solVaultLen || !usd && !bytes.HasPrefix(d, []byte(solTag)) {
		return nil, errors.New("that isn't one of our vaults")
	}
	n := func(i int) uint64 { return binary.LittleEndian.Uint64(d[72+8*i:]) }
	v := &solVault{USD: usd, ID: n(0), Opened: n(1), Amount: n(2), UserDep: n(3), ExchDep: n(4), ExitDelay: n(5),
		ExitStart: n(6), Ended: n(7), Nonce: n(8), UserAmount: n(9),
		HasState: d[152] != 0, Status: d[153], UserPaid: d[154]&1 != 0, ExchPaid: d[154]&2 != 0}
	copy(v.User[:], d[8:])
	copy(v.Exchange[:], d[40:])
	return v, nil
}

// solStateMsg is what both sides sign for a state; solSettleMsg to settle.
// opened is the slot the vault was opened in: a vault opened later at the same
// address can't use them.
func solStateMsg(vault solAddr, opened, nonce, user uint64) []byte {
	return solMsg("castlekeep-state", vault, opened, nonce, user)
}

func solSettleMsg(vault solAddr, opened, nonce, user uint64) []byte {
	return solMsg("castlekeep-settle", vault, opened, nonce, user)
}

func solMsg(prefix string, vault solAddr, opened, nonce, user uint64) []byte {
	return append(append([]byte(prefix), vault[:]...), le64(opened, nonce, user)...)
}

// solBothSigned is the call to Solana's Ed25519 program that has to come right
// before a split: it checks both signatures on the message. The vault program
// only takes it laid out exactly like this.
func solBothSigned(user, exch solAddr, userSig, exchSig, msg []byte) solStep {
	d := []byte{2, 0}
	for i := 0; i < 2; i++ {
		for _, f := range []int{94 + 64*i, 0xffff, 30 + 32*i, 0xffff, 222, len(msg), 0xffff} {
			d = binary.LittleEndian.AppendUint16(d, uint16(f))
		}
	}
	d = append(append(d, user[:]...), exch[:]...)
	d = append(append(d, userSig...), exchSig...)
	return solStep{program: solEd25519, data: append(d, msg...)}
}

// solProgram is a vault program at its address, and its steps: the one for SOL,
// or the one for dollars (chain_sol_dollars.go), which also wants to know the
// token accounts.
type solProgram struct {
	addr solAddr
	usd  bool
}

func (p solProgram) step(kind byte, data []byte, accts ...solAcct) solStep {
	return solStep{p.addr, accts, append([]byte{kind}, data...)}
}

func (p solProgram) open(user, exch solAddr, id uint64, delay time.Duration, lamports uint64) solStep {
	v := solVaultAddr(p.addr, user, exch, id)
	data := append(exch[:], le64(id, uint64(delay/time.Second), lamports)...)
	if p.usd {
		return p.step(0, data, solAcct{user, true, true}, solAcct{v, false, true}, solAcct{p.purse(v), false, true}, solAcct{p.dollarsOf(user), false, true},
			solAcct{addr: p.dollar()}, solAcct{addr: solSystem}, solAcct{addr: solToken})
	}
	return p.step(0, data, solAcct{user, true, true}, solAcct{v, false, true}, solAcct{addr: solSystem})
}

func (p solProgram) fund(exch, vault solAddr, lamports uint64) solStep {
	if p.usd {
		return p.step(1, le64(lamports), solAcct{exch, true, false}, solAcct{vault, false, true}, solAcct{p.purse(vault), false, true},
			solAcct{p.dollarsOf(exch), false, true}, solAcct{addr: solToken})
	}
	return p.step(1, le64(lamports), solAcct{exch, true, true}, solAcct{vault, false, true}, solAcct{addr: solSystem})
}

// settle and submit each need solBothSigned right before them.
func (p solProgram) settle(vault solAddr, nonce, user uint64) solStep {
	return p.step(2, le64(nonce, user), solAcct{vault, false, true}, solAcct{addr: solIxList})
}

func (p solProgram) submit(vault solAddr, nonce, user uint64) solStep {
	return p.step(4, le64(nonce, user), solAcct{vault, false, true}, solAcct{addr: solIxList})
}

func (p solProgram) exit(who, vault solAddr) solStep {
	return p.step(3, nil, solAcct{who, true, false}, solAcct{vault, false, true})
}

func (p solProgram) finalize(vault solAddr) solStep {
	return p.step(5, nil, solAcct{vault, false, true})
}

// pay pays one side of an ended vault: whose address it's given.
func (p solProgram) pay(vault, to solAddr) solStep {
	if p.usd {
		return p.step(6, nil, solAcct{vault, false, true}, solAcct{addr: to}, solAcct{p.purse(vault), false, true}, solAcct{p.dollarsOf(to), false, true}, solAcct{addr: solToken})
	}
	return p.step(6, nil, solAcct{vault, false, true}, solAcct{to, false, true})
}

// remove gives an ended vault's deposit back to the user, one exit window later.
func (p solProgram) remove(vault, user solAddr) solStep {
	if p.usd {
		return p.step(7, nil, solAcct{vault, false, true}, solAcct{user, false, true}, solAcct{p.purse(vault), false, true}, solAcct{p.dollarsOf(user), false, true}, solAcct{addr: solToken})
	}
	return p.step(7, nil, solAcct{vault, false, true}, solAcct{user, false, true})
}

// solRefusals are the programs' own reasons (enum No in their lib.rs).
var solRefusals = map[int]string{
	1: "nothing locked", 2: "bad exchange address", 3: "exit delay too short", 4: "exit delay too long",
	5: "wrong address", 6: "that vault is already open", 7: "no such vault", 8: "vault is closed",
	9: "an exit is in progress", 10: "only the user or exchange can do this",
	11: "only the exchange can add buying capacity", 12: "no exit has been requested",
	13: "the exit window has ended", 14: "the exit window is still running",
	15: "a newer state was already submitted", 16: "split is larger than the vault",
	17: "missing a valid signature from both sides", 18: "the vault is still open", 19: "already paid",
	20: "not everybody is paid yet", 21: "too soon", 22: "missing a signature",
	// only the dollar program's
	23: "the dollar is there already", 24: "too many dollars at once", 25: "there aren't enough dollars",
	26: "somebody has no account for dollars",
}

// ------------------------------------------------------------------ a node

// solNode asks a Solana node over JSON-RPC.
type solNode struct {
	url string
	hc  http.Client
	via func(method string, params []any) (json.RawMessage, error) // an engine's own way of asking (chain_sol_engine.go)

	final bool // a public network: only what can't be undone any more counts
}

// level is how sure the network has to be of what it answers.
func (n *solNode) level() string {
	if n.final {
		return "finalized"
	}
	return "confirmed"
}

func newSolNode(url string) *solNode {
	return &solNode{url: url, hc: http.Client{Timeout: 30 * time.Second}}
}

// solRefused is a transaction the network turned down.
type solRefused struct {
	code int // the vault program's reason, 0 if it wasn't that
	why  string
}

func (e *solRefused) Error() string { return e.why }

func (n *solNode) ask(method string, out any, params ...any) error {
	if params == nil {
		params = []any{}
	}
	if n.via != nil {
		raw, err := n.via(method, params)
		if err != nil || out == nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return err
	}
	resp, err := n.hc.Post(n.url, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	var r struct {
		Result json.RawMessage
		Error  *struct {
			Code    int
			Message string
			Data    struct {
				Err json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return fmt.Errorf("the Solana node answered %s: %.200s", resp.Status, raw)
	}
	if r.Error != nil {
		if e := r.Error.Data.Err; len(e) > 0 && string(e) != "null" {
			return solRefusal(e)
		}
		return fmt.Errorf("%s: %s", method, r.Error.Message)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(r.Result, out)
}

// solRefusal puts the network's reason into words.
func solRefusal(raw json.RawMessage) error {
	var e struct {
		InstructionError []json.RawMessage
	}
	var custom struct{ Custom *int }
	if json.Unmarshal(raw, &e) == nil && len(e.InstructionError) == 2 &&
		json.Unmarshal(e.InstructionError[1], &custom) == nil && custom.Custom != nil {
		if why := solRefusals[*custom.Custom]; why != "" {
			return &solRefused{*custom.Custom, why}
		}
	}
	switch s := string(raw); {
	case strings.Contains(s, "InsufficientFundsForRent"):
		return &solRefused{0, "Solana wants a little SOL in every account that isn't empty (0.00089088 is always enough), and this would leave too little in one"}
	case strings.Contains(s, "InsufficientFundsForFee"), strings.Contains(s, "AccountNotFound"):
		return &solRefused{0, "there isn't enough SOL for the network fee"}
	case strings.Contains(s, "BlockhashNotFound"):
		return &solRefused{0, "it took too long to send, so the network doesn't take it any more. Try again"}
	default:
		return &solRefused{0, "Solana refused it: " + s}
	}
}

// block is a recent block's hash, for a new transaction.
func (n *solNode) block() (h [32]byte, err error) {
	h, _, err = n.blockUntil()
	return h, err
}

// blockUntil also gives the last block height it's good for.
func (n *solNode) blockUntil() (h [32]byte, until uint64, err error) {
	var r struct {
		Value struct {
			Blockhash            string
			LastValidBlockHeight uint64
		}
	}
	if err = n.ask("getLatestBlockhash", &r, map[string]string{"commitment": "confirmed"}); err == nil {
		var a solAddr
		a, err = parseSolAddr(r.Value.Blockhash)
		h = a
	}
	return h, r.Value.LastValidBlockHeight, err
}

func (n *solNode) balance(a solAddr) (uint64, error) {
	var r struct{ Value uint64 }
	err := n.ask("getBalance", &r, a.String(), map[string]string{"commitment": n.level()})
	return r.Value, err
}

// vault reads a vault; nil if there's none at that address.
func (n *solNode) vault(program, at solAddr) (*solVault, error) {
	v, _, err := n.vaultAt(program, at)
	return v, err
}

// vaultAt also says as of which slot the answer is.
func (n *solNode) vaultAt(program, at solAddr) (*solVault, uint64, error) {
	data, slot, err := n.data(program, at)
	if err != nil || data == nil {
		return nil, slot, err
	}
	v, err := parseSolVault(data)
	return v, slot, err
}

// data is what an account of a program holds; nil if there's no such account.
func (n *solNode) data(program, at solAddr) ([]byte, uint64, error) {
	var r struct {
		Context struct{ Slot uint64 }
		Value   *struct {
			Data  []string
			Owner string
		}
	}
	err := n.ask("getAccountInfo", &r, at.String(), map[string]string{"commitment": n.level(), "encoding": "base64"})
	if err != nil || r.Value == nil || r.Value.Owner == solSystem.String() {
		return nil, r.Context.Slot, err
	}
	if r.Value.Owner != program.String() || len(r.Value.Data) == 0 {
		return nil, r.Context.Slot, fmt.Errorf("%s belongs to %s, not to the program it should", at, r.Value.Owner)
	}
	d, err := base64.StdEncoding.DecodeString(r.Value.Data[0])
	return d, r.Context.Slot, err
}

// send signs the steps as one transaction and sends it. The first key pays the
// fee. A *solRefused means the network checked it and said no.
func (n *solNode) send(steps []solStep, keys ...ed25519.PrivateKey) (id string, err error) {
	block, err := n.block()
	if err != nil {
		return "", err
	}
	tx, id, err := solSign(block, steps, keys...)
	if err != nil {
		return "", err
	}
	return id, n.ask("sendTransaction", nil, base64.StdEncoding.EncodeToString(tx),
		map[string]string{"encoding": "base64", "preflightCommitment": "confirmed"})
}

// done says whether a transaction is confirmed; an error if it was refused.
func (n *solNode) done(id string) (bool, error) {
	slot, err := n.doneAt(id)
	return slot > 0, err
}

// doneAt gives the slot it happened in, 0 if it isn't confirmed yet.
func (n *solNode) doneAt(id string) (uint64, error) {
	var r struct {
		Value []*struct {
			Slot   uint64
			Err    json.RawMessage
			Status string `json:"confirmationStatus"`
		}
	}
	if err := n.ask("getSignatureStatuses", &r, []string{id}, map[string]bool{"searchTransactionHistory": true}); err != nil {
		return 0, err
	}
	if len(r.Value) == 0 || r.Value[0] == nil {
		return 0, nil
	}
	s := r.Value[0]
	if s.Status != "finalized" && (n.final || s.Status != "confirmed") {
		return 0, nil
	}
	if len(s.Err) > 0 && string(s.Err) != "null" {
		return s.Slot, solRefusal(s.Err)
	}
	return max(1, s.Slot), nil
}
