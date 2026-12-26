package main

// Sending coins out of the wallet (separate programs and the browser wallet):
// to a friend, back to a faucet, or to another wallet of your own. Only the
// coins in the wallet itself move; a vault's coins stay where they are.
//
// The page first asks for a quote (/api/send: the fee, what leaves the
// wallet, what kind of address it is), then sends with the "send" action.
// Bitcoin and Litecoin: one transaction from the wallet's coins, change to
// a new address, the fee at the current rate for its size (chain_btc_fees.go). EVM
// chains: a plain transfer from the wallet's address; while a vault is open
// it keeps back enough for the gas of leaving it alone. Dollars (usdSendTo)
// are a call to their token, with its fee in the network's own coin.
//
// Test networks only: addresses for a main network are refused.

import (
	http "castlekeep-console/nethttp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/btcutil/bech32"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

const (
	sendDust = 546 // the smallest payment (or change) worth an output, in sats

	// EVM: gas kept back while a vault is open, so the wallet can still leave
	// it alone (request the exit, submit a state, pay out). The
	// quantum-resistant contract's signatures need more.
	sendKeepGas   = 200_000
	sendKeepGasPQ = 600_000
)

// SendReq asks for a quote, or sends (the "send" action carries the same).
type SendReq struct {
	Chain   string `json:"chain"`
	Address string `json:"address"`
	Sats    int64  `json:"sats"`
	All     bool   `json:"all"` // everything the wallet can send (Sats is then ignored)

	// Address can be a friend's username (wallet_friends.go). Sending then says
	// what the quote had in Friend.Pays, and that another wallet than last time is fine.
	Pays  string `json:"pays"`
	Trust bool   `json:"trust"`
	who   string // the username

	// What it's for (wallet_requests.go), whether the friend is told who it's
	// from, and the check code a payment link came with.
	Text string `json:"text"`
	Tell bool   `json:"tell"`
	Code string `json:"code"`
	pay  *payTo
}

// SendQuote is what a send does, or did.
type SendQuote struct {
	Chain   string
	Address string  // as it will be paid
	Who     string  `json:",omitempty"` // the friend it belongs to, when paid by username
	Friend  *Friend `json:",omitempty"`
	Kind    string  // "SegWit address", "Taproot address", "address" (EVM)...
	Sats    int64   // what arrives
	Fee     int64   // the network fee (EVM: the most it can be)
	FeeIn   string  `json:",omitempty"` // the coin the fee is in, if not this one (then Total is without it)
	Total   int64   // what leaves the wallet
	Left    int64   // what stays in the wallet
	Most    int64   // the most that can be sent (what Max fills in)
	Note    string  // how the fee was worked out
	Warn    string  `json:",omitempty"`
	Txid    string  `json:",omitempty"` // once sent
	Error   string  `json:",omitempty"`
	Untold  string  `json:",omitempty"` // the friend couldn't be told who it's from
	pay     *payTo
}

// ------------------------------------------------------------------ addresses

// sendScript reads a Bitcoin or Litecoin address for this chain's network
// and answers the output script that pays it, and what kind it is.
func sendScript(text string, params *chaincfg.Params, coin string) ([]byte, string, error) {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil, "", userErr("Type or paste the address to send to.")
	}
	if isEVMAddr(s) {
		return nil, "", userErr("That's an address on an EVM chain (Ethereum, Polygon, Base...), not a %s one.", coin)
	}
	low := strings.ToLower(s)
	for _, p := range []string{"bc1", "ltc1"} {
		if strings.HasPrefix(low, p) {
			return nil, "", userErr("That's an address on a main network, where coins are real. Castlekeep only uses test networks, so it won't send there.")
		}
	}
	if i := strings.LastIndexByte(low, '1'); i > 0 && (s == low || s == strings.ToUpper(s)) {
		hrp := low[:i]
		if hrp == "tb" || hrp == "bcrt" || hrp == "rltc" || hrp == "tltc" || hrp == params.Bech32HRPSegwit {
			if hrp != params.Bech32HRPSegwit {
				return nil, "", userErr("That address is for another test network (it starts %s1); this %s runs on one whose addresses start %s1.", hrp, coin, params.Bech32HRPSegwit)
			}
			return segwitScript(low)
		}
	}
	if a, err := btcutil.DecodeAddress(s, &chaincfg.MainNetParams); err == nil && a.IsForNet(&chaincfg.MainNetParams) {
		return nil, "", userErr("That's an address on a main network, where coins are real. Castlekeep only uses test networks, so it won't send there.")
	}
	a, err := btcutil.DecodeAddress(s, params)
	if err != nil || !a.IsForNet(params) {
		return nil, "", userErr("That isn't a %s test-network address. Check it was copied whole.", coin)
	}
	script, err := txscript.PayToAddrScript(a)
	if err != nil {
		return nil, "", userErr("Castlekeep can't send to that kind of address.")
	}
	kind := "older-style address"
	if _, ok := a.(*btcutil.AddressScriptHash); ok {
		kind = "older-style script address"
	}
	return script, kind, nil
}

// segwitScript reads a SegWit (version 0) or Taproot (version 1) address:
// bech32 for version 0, bech32m for version 1, as the rules say.
func segwitScript(addr string) ([]byte, string, error) {
	bad := userErr("That address doesn't check out: a letter is wrong or missing. Copy it again.")
	_, data, ver, err := bech32.DecodeGeneric(addr)
	if err != nil || len(data) < 1 {
		return nil, "", bad
	}
	prog, err := bech32.ConvertBits(data[1:], 5, 8, false)
	if err != nil {
		return nil, "", bad
	}
	switch {
	case data[0] == 0 && ver == bech32.Version0 && len(prog) == 20:
		return append([]byte{txscript.OP_0, 20}, prog...), "SegWit address", nil
	case data[0] == 0 && ver == bech32.Version0 && len(prog) == 32:
		return append([]byte{txscript.OP_0, 32}, prog...), "SegWit script address", nil
	case data[0] == 1 && ver == bech32.VersionM && len(prog) == 32:
		return append([]byte{txscript.OP_1, 32}, prog...), "Taproot address", nil
	case data[0] > 1 && data[0] <= 16:
		return nil, "", userErr("That's a kind of address that isn't in use yet, so Castlekeep won't send to it.")
	}
	return nil, "", bad
}

// evmAddress checks an EVM address, with its checksum when it has mixed
// case (EIP-55), and answers it in the checksummed form.
func evmAddress(text, coin string) (string, error) {
	s := strings.TrimSpace(text)
	if s == "" {
		return "", userErr("Type or paste the address to send to.")
	}
	if !isEVMAddr(s) {
		if len(s) > 2 && !strings.HasPrefix(strings.ToLower(s), "0x") {
			return "", userErr("That isn't an address on %s: those start with 0x and have 40 more letters and digits.", coin)
		}
		return "", userErr("That isn't a whole address: it should be 0x and 40 letters and digits. Check it was copied whole.")
	}
	sum := checksumAddr(s)
	hexPart := s[2:]
	if hexPart != strings.ToLower(hexPart) && hexPart != strings.ToUpper(hexPart) && s != sum {
		return "", userErr("That address doesn't check out (its capital letters don't match): a letter is wrong. Copy it again.")
	}
	return sum, nil
}

// checksumAddr writes an EVM address with EIP-55 capitals.
func checksumAddr(addr string) string {
	low := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(addr, "0x"), "0X"))
	h := hex.EncodeToString(keccak([]byte(low)))
	out := []byte(low)
	for i, c := range out {
		if c >= 'a' && c <= 'f' && h[i] >= '8' {
			out[i] = c - 32
		}
	}
	return "0x" + string(out)
}

// ------------------------------------------------------------------ Bitcoin and Litecoin

// Send quotes (send false) or sends coins from the wallet to an address, or
// to a friend by username.
func (w *Wallet) Send(r SendReq, send bool) (SendQuote, error) {
	friend, err := w.payee(&r, send) // wallet_friends.go
	if err != nil {
		return SendQuote{}, err
	}
	r.pay = &payTo{user: r.who, text: shortText(r.Text, payTextMost)}
	if friend != nil && send && r.Tell {
		w.teller(r.pay, r.Chain) // wallet_requests.go
	}
	var q SendQuote
	if isEVM(r.Chain) {
		q, err = w.ethSend(r, send)
	} else {
		q, err = w.utxoSend(r, send)
	}
	if err != nil {
		return q, err
	}
	if q.Friend = friend; friend != nil && send {
		w.notePaid(friend)
		q.Untold = r.pay.lost
	}
	return q, nil
}

// utxoSend is Send on Bitcoin and Litecoin.
func (w *Wallet) utxoSend(r SendReq, send bool) (SendQuote, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	wc, err := w.chain(r.Chain)
	if err != nil {
		return SendQuote{}, err
	}
	t := wc.cfg.Info.Ticker
	script, kind, err := sendScript(r.Address, &wc.cfg.Params, wc.cfg.Info.Name)
	if err != nil {
		return SendQuote{}, err
	}
	if !r.All && r.Sats <= sendDust {
		return SendQuote{}, userErr("Send more than %s: smaller payments aren't passed on by the network.", fmtCoin(sendDust, t))
	}
	var have int64
	for _, u := range wc.coins {
		if wc.live(u) {
			have += u.amt
		}
	}
	if have == 0 {
		return SendQuote{}, userErr("Your wallet has no %s to send.", t)
	}
	var change []byte
	fee := int64(txFee)
	var tx *wire.MsgTx
	var sats int64
	for try := 0; ; try++ {
		tx = wire.NewMsgTx(2)
		prevs := map[wire.OutPoint]*wire.TxOut{}
		var coins []utxo
		var in int64
		if r.All {
			coins, in = wc.pick(have, false, nil)
			sats = in - fee
			if sats <= sendDust {
				return SendQuote{}, userErr("Your wallet holds %s, which is about what the network fee to send it would be (%s).", fmtCoin(in, t), fmtCoin(fee, t))
			}
		} else {
			sats = r.Sats
			if coins, in = wc.pick(sats+fee, false, nil); in < sats+fee {
				if in >= sats {
					return SendQuote{}, userErr("Your wallet holds %s, and sending %s also needs a network fee of about %s. Send a little less, or press Max.", fmtCoin(in, t), fmtCoin(sats, t), fmtCoin(fee, t))
				}
				return SendQuote{}, userErr("Your wallet holds %s.", fmtCoin(in, t))
			}
		}
		for _, u := range coins {
			op := u.op
			tx.AddTxIn(wire.NewTxIn(&op, nil, nil))
			prevs[op] = wire.NewTxOut(u.amt, wc.scriptOf(u))
		}
		tx.AddTxOut(wire.NewTxOut(sats, script))
		if ch := in - sats - fee; ch > sendDust {
			if change == nil {
				change = wc.hd.fresh()
			}
			tx.AddTxOut(wire.NewTxOut(ch, change))
		}
		if err := wc.signInputs(tx, prevs); err != nil {
			return SendQuote{}, err
		}
		if want := wc.c.feeFor(vsize(tx)); want > fee && try < 3 {
			fee = want
			continue
		}
		fee = in - sats
		if len(tx.TxOut) > 1 {
			fee -= tx.TxOut[1].Value
		}
		break
	}
	q := SendQuote{Chain: r.Chain, Address: strings.TrimSpace(r.Address), Who: r.who, pay: r.pay, Kind: kind, Sats: sats, Fee: fee, Total: sats + fee,
		Left: have - sats - fee, Note: wc.c.feeNote()}
	// The most: every coin, less the fee for spending them all to one output.
	vb := int64(childOverheadB + 43)
	for _, u := range wc.coins {
		if wc.live(u) {
			vb += inputVB(wc.scriptOf(u))
		}
	}
	q.Most = max(0, have-wc.c.feeFor(vb))
	if r.All {
		q.Most = sats
	}
	if w.anyOpen(r.Chain, false) {
		q.Warn = "Your vault is open. Coins left in your wallet let it speed up an exit if the network is busy, so keep a little here."
	}
	if wc.ours(script) {
		q.Warn = "That's one of this wallet's own addresses: the coins come back here, less the fee."
	}
	if !send {
		return q, nil
	}
	err = w.post(wc, tx, func() func() {
		return w.sending(q, tx.TxHash().String()) // wallet_requests.go
	})
	if err != nil {
		return SendQuote{}, userErr("The network refused the payment: %v", err)
	}
	q.Txid = tx.TxHash().String()
	if v := wc.vault; v != nil {
		v.log("Sent %s from your wallet to %s (fee %s)", fmtCoin(sats, t), q.to(), fmtCoin(fee, t))
	}
	return q, nil
}

// to is who or what a payment goes to, for messages.
func (q SendQuote) to() string {
	if q.Who != "" {
		return q.Who
	}
	return shortAddr(q.Address)
}

// shortAddr is an address with its middle left out, for messages.
func shortAddr(a string) string {
	if len(a) <= 20 {
		return a
	}
	return a[:10] + "…" + a[len(a)-6:]
}

// ------------------------------------------------------------------ EVM chains

// ethSend quotes or sends a plain transfer from the wallet's address.
func (w *Wallet) ethSend(r SendReq, send bool) (SendQuote, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	we := w.evm[evmID(r.Chain)]
	if we == nil {
		return SendQuote{}, userErr("Unknown chain.")
	}
	t, name := we.ticker, evmName(we.id)
	to := ""
	var err error
	if we.c.sol != nil {
		to, err = solAddress(r.Address)
	} else {
		to, err = evmAddress(r.Address, name)
	}
	if err != nil {
		return SendQuote{}, err
	}
	switch {
	case strings.EqualFold(to, we.addr):
		return SendQuote{}, userErr("That's your own wallet's address.")
	case w.ownContract(we.id, to):
		return SendQuote{}, userErr("That's one of the vault %ss' addresses. To put coins in a vault, use Lock on the Trade page.", contractWord(r.Chain))
	}
	if !r.All && r.Sats <= 0 {
		return SendQuote{}, userErr("Type how much to send.")
	}
	if isUSD(we.id) {
		return w.usdSendTo(we, to, r, send)
	}
	bal, err := we.c.free(we.addr) // what a waiting transaction needs can't be sent
	if err != nil {
		return SendQuote{}, userErr("Couldn't ask the %s node for your balance: %v", name, err)
	}
	if bal.Sign() == 0 {
		if we.c.balance(we.addr).Sign() > 0 {
			return SendQuote{}, errPromised
		}
		return SendQuote{}, userErr("Your wallet has no %s to send.", t)
	}
	if we.c.sol != nil {
		return w.solSendTo(we, to, bal, r, send)
	}
	held := new(big.Int).Sub(we.c.balance(we.addr), bal) // what waiting transactions need
	tip, maxFee, err := we.c.feeCaps()
	if err != nil {
		return SendQuote{}, userErr("Couldn't ask the %s node for its fees: %v", name, err)
	}
	// A transfer to an ordinary address uses exactly 21,000 gas; to a
	// contract, what the node estimates plus some room.
	gas := big.NewInt(21_000)
	if code, err := we.c.callStr("eth_getCode", to, "latest"); err != nil {
		return SendQuote{}, userErr("Couldn't ask the %s node about that address: %v", name, err)
	} else if code != "0x" && code != "" {
		est := map[string]string{"from": we.addr, "to": to}
		if !r.All {
			est["value"] = "0x" + toWei(r.Sats).Text(16)
		}
		g, err := we.c.callStr("eth_estimateGas", est, "latest")
		if err != nil {
			return SendQuote{}, userErr("The %s network wouldn't take that payment: %s", name, revertReason(err))
		}
		gas = mulDiv(hexBig(g), 13, 10)
	}
	feeWei := new(big.Int).Mul(gas, maxFee)
	feeWei.Add(feeWei, we.c.postingFee())
	keep := new(big.Int)
	keep.Mul(big.NewInt(w.exitGas(we.id)), maxFee)
	room := new(big.Int).Sub(bal, feeWei)
	room.Sub(room, keep)
	most := max(0, fromWei(room)) // whole units: what's under one stays
	fee := (feeWei.Int64() + weiPerUnit - 1) / weiPerUnit
	q := SendQuote{Chain: r.Chain, Address: to, Who: r.who, pay: r.pay, Kind: "address", Fee: fee, Most: most,
		Note: fmt.Sprintf("Network fee: at most %s (%s gas at up to %s gwei); usually less, and what isn't used stays in your wallet", fmtCoin(fee, t), groupInt(gas.Int64()), gweiText(maxFee))}
	if keep.Sign() > 0 {
		q.Warn = fmt.Sprintf("Your vault is open, so about %s stays in your wallet for the gas of leaving it alone if you ever need to.", fmtCoin(keep.Int64()/weiPerUnit, t))
	}
	if r.All {
		if most <= 0 {
			return SendQuote{}, userErr("Your wallet holds %s, which doesn't cover the network fee%s.", fmtCoin(fromWei(bal), t), map[bool]string{true: " and what's kept back for your vault", false: ""}[keep.Sign() > 0])
		}
		q.Sats = most
	} else {
		q.Sats = r.Sats
		if r.Sats > most {
			if held.Sign() > 0 && r.Sats <= fromWei(new(big.Int).Add(room, held)) {
				return SendQuote{}, errPromised
			}
			if keep.Sign() > 0 {
				return SendQuote{}, userErr("You can send at most %s: the network fee and what's kept back for your vault come out of your wallet too.", fmtCoin(most, t))
			}
			return SendQuote{}, userErr("You can send at most %s: the network fee comes out of your wallet too.", fmtCoin(most, t))
		}
	}
	q.Total = q.Sats + fee
	q.Left = max(0, fromWei(bal)-q.Total)
	if !send {
		return q, nil
	}
	return w.evmPay(we, q, map[string]string{"from": we.addr, "to": to, "value": "0x" + toWei(q.Sats).Text(16), "gas": "0x" + gas.Text(16),
		"maxFeePerGas": "0x" + maxFee.Text(16), "maxPriorityFeePerGas": "0x" + tip.Text(16)})
}

// exitGas is the gas to keep back for leaving this network's open vaults
// alone: a dollar vault's comes out of its network's coin too (w.mu held).
func (w *Wallet) exitGas(chain string) (gas int64) {
	for _, e := range w.allHeld() {
		for _, id := range []string{netOf(chain), usdOn(netOf(chain))} {
			switch we := e.evm[id]; {
			case we == nil || we.vault == nil || we.vault.closed != "":
			case we.vault.pq != nil:
				gas += sendKeepGasPQ
			default:
				gas += sendKeepGas
			}
		}
	}
	return gas
}

// ownContract: the address is one of Castlekeep's contracts on this network,
// at any exchange. What's sent there is lost (w.mu held).
func (w *Wallet) ownContract(chain, to string) bool {
	for _, e := range w.allHeld() {
		for _, id := range []string{netOf(chain), usdOn(netOf(chain))} {
			we := e.evm[id]
			if we == nil {
				continue
			}
			if we.isContract(to) || isUSD(id) && we.c.sol == nil && we.c.contract != "" && strings.EqualFold(to, tokenOf(we.c.contract)) {
				return true
			}
		}
	}
	return false
}

// usdSendTo quotes or sends dollars from the wallet's address (w.mu held).
// They get there when a dollar vault is settled or left.
func (w *Wallet) usdSendTo(we *wEth, to string, r SendReq, send bool) (SendQuote, error) {
	if we.c.contract == "" {
		return SendQuote{}, userErr("Dollars aren't ready yet. Try again in a moment.")
	}
	if !r.All {
		if err := wholeCents(we.id, r.Sats); err != nil {
			return SendQuote{}, err
		}
	}
	net, _ := evmByID(netOf(we.id))
	free, err := we.c.freeDollars(we.addr)
	if err != nil {
		return SendQuote{}, userErr("Couldn't ask the network for your dollars. Try again in a moment.")
	}
	most := fromWei(free) / usdCent * usdCent
	if has := we.c.coins(we.addr); most == 0 || !r.All && r.Sats > most {
		switch {
		case has > most && (r.All || r.Sats <= has):
			return SendQuote{}, userErr("An earlier transaction of yours is still waiting for a block and needs those dollars. Try again once it's confirmed.")
		case w.anyOpen(we.id, false):
			return SendQuote{}, userErr("Your wallet has %s outside your vault. To send the dollars in the vault, settle it first: then they're in your wallet.", fmtCoin(most, "USD"))
		case most == 0:
			return SendQuote{}, userErr("Your wallet has no dollars to send. Move some into a dollar vault and settle it: then they're in your wallet.")
		}
		return SendQuote{}, userErr("You can send at most %s.", fmtCoin(most, "USD"))
	}
	sats := r.Sats
	if r.All {
		sats = most
	}
	if we.c.sol != nil {
		return w.solUSDSend(we, to, r, sats, fromWei(free), most, send)
	}
	tip, maxFee, err := we.c.feeCaps()
	if err != nil {
		return SendQuote{}, userErr("Couldn't ask the network for its fees. Try again in a moment.")
	}
	data := calldata("transfer(address,uint256)", wordAddr(to), wordInt(toWei(sats)))
	g, err := we.c.callStr("eth_estimateGas", map[string]string{"from": we.addr, "to": tokenOf(we.c.contract), "data": data}, "latest")
	if err != nil {
		return SendQuote{}, userErr("The network wouldn't take that payment: %s", revertReason(err))
	}
	gas := mulDiv(hexBig(g), 13, 10)
	feeWei := new(big.Int).Mul(gas, maxFee)
	feeWei.Add(feeWei, we.c.postingFee())
	keep := new(big.Int).Mul(big.NewInt(w.exitGas(we.id)), maxFee)
	bal, err := we.c.free(we.addr)
	if err != nil {
		return SendQuote{}, userErr("Couldn't ask the network for your balance. Try again in a moment.")
	}
	fee := fromWei(feeWei) + 1
	if need := new(big.Int).Add(feeWei, keep); bal.Cmp(need) < 0 {
		return SendQuote{}, userErr("Sending dollars needs up to %s of test %s in your wallet for %s's network fee%s, and it has %s.", fmtCoin(fromWei(need)+1, net.Ticker), net.Ticker, net.Name,
			map[bool]string{true: " and for leaving your open vault alone", false: ""}[keep.Sign() > 0], fmtCoin(fromWei(bal), net.Ticker))
	}
	q := SendQuote{Chain: we.id, Address: to, Who: r.who, pay: r.pay, Kind: "address on " + net.Name, Sats: sats, Fee: fee, FeeIn: net.Ticker, Total: sats, Left: fromWei(free) - sats, Most: most,
		Note: "The network fee comes out of your " + net.Ticker + ", not your dollars; what isn't used stays there",
		Warn: "They're test dollars: whoever gets them needs a Castlekeep wallet to see them."}
	if !send {
		return q, nil
	}
	return w.evmPay(we, q, map[string]string{"from": we.addr, "to": tokenOf(we.c.contract), "data": data, "gas": "0x" + gas.Text(16),
		"maxFeePerGas": "0x" + maxFee.Text(16), "maxPriorityFeePerGas": "0x" + tip.Text(16)})
}

// evmPay sends a payment out of the wallet and writes it down (w.mu held).
func (w *Wallet) evmPay(we *wEth, q SendQuote, tx map[string]string) (SendQuote, error) {
	t := we.ticker
	undo := func() {}
	before := func(hash string) error {
		undo = w.sending(q, hash) // wallet_requests.go
		return w.saveNow()
	}
	hash, err := we.c.sendAs(tx, nil, &TxInfo{Label: "Sent from your wallet", before: before}, "Sent from your wallet", "Payment refused")
	if err != nil {
		undo()
		w.save()
		return SendQuote{}, userErr("The %s network refused the payment: %s", evmName(we.id), revertReason(err))
	}
	q.Txid = hash
	if q.pay != nil && q.pay.tell != nil {
		q.pay.tell(hash) // (a test chain's node that signs by itself says the id only now)
	}
	if v := we.vault; v != nil {
		v.Events = append(v.Events, fmt.Sprintf("Sent %s from your wallet to %s", fmtCoin(q.Sats, t), q.to()))
	}
	return q, nil
}

// gweiText is a fee per gas in gwei, for the page.
func gweiText(wei *big.Int) string {
	f, _ := new(big.Float).Quo(new(big.Float).SetInt(wei), big.NewFloat(1e9)).Float64()
	switch {
	case f >= 10:
		return fmt.Sprintf("%.0f", f)
	case f >= 0.1:
		return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", f), "0"), ".")
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.4f", f), "0"), ".")
}

// groupInt writes 21000 as 21,000.
func groupInt(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// ------------------------------------------------------------------ the page

// sendAPI is the page's /api/send: POST a SendReq for a quote. Sending itself
// goes through /api/action ("send"), like every other action.
func sendAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		var req SendReq
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil {
			writeJSON(rw, SendQuote{Error: "Send a quote request."})
			return
		}
		q, err := w.Send(req, false)
		if err != nil {
			q = SendQuote{Error: err.Error()}
			if !errors.Is(err, errUser) {
				q.Error = "Something went wrong: " + err.Error()
			}
		}
		writeJSON(rw, q)
	}
}

// sendText is the message for the page once a payment is sent (EVM: the fee
// is the most it can be).
func sendText(q SendQuote, ticker, then string) string {
	fee := "network fee"
	if isEVM(q.Chain) {
		fee += " at most"
	}
	in := ticker
	if q.FeeIn != "" {
		in = q.FeeIn
	}
	text := fmt.Sprintf("Sent %s to %s (%s %s). %s", fmtCoin(q.Sats, ticker), q.to(), fee, fmtCoin(q.Fee, in), then)
	if q.Untold != "" {
		text += " " + q.Untold
	}
	return text
}
