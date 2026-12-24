package main

// Signing EVM transactions locally (EIP-1559, type 2), the way a public
// network needs them: each separate program signs its own transactions with
// its own key and sends them with eth_sendRawTransaction, on the local test
// nodes too. (The one-program console lets its node send "as" an account.)
//
// It knows a transaction's hash before sending it, so it can save what it's
// about to do first and send the same one again (chain_evm_again.go).
//
// Test networks only. Not audited.

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/btcsuite/btcd/btcec/v2"
)

// ------------------------------------------------------------------ RLP

func rlpBytes(b []byte) []byte {
	if len(b) == 1 && b[0] < 0x80 {
		return b
	}
	return append(rlpLen(len(b), 0x80), b...)
}

func rlpList(items ...[]byte) []byte {
	var body []byte
	for _, it := range items {
		body = append(body, it...)
	}
	return append(rlpLen(len(body), 0xc0), body...)
}

func rlpLen(n int, base byte) []byte {
	if n < 56 {
		return []byte{base + byte(n)}
	}
	var lb []byte
	for v := n; v > 0; v >>= 8 {
		lb = append([]byte{byte(v)}, lb...)
	}
	return append([]byte{base + 55 + byte(len(lb))}, lb...)
}

func rlpInt(v *big.Int) []byte {
	if v == nil || v.Sign() == 0 {
		return rlpBytes(nil)
	}
	return rlpBytes(v.Bytes())
}

func hexBytes(s string) []byte {
	b, _ := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	return b
}

// ------------------------------------------------------------------ signing

// signer returns the key for an address this engine may sign for (nil: none).
type signerFunc func(addr string) *btcec.PrivateKey

// sendSigned signs tx (from, to, value, data, gas as hex strings) with key
// and sends it. It returns the transaction hash. before (if any) is told the
// hash first, to write down and save what's about to be sent; nothing is sent
// if it fails. With an error and a hash, the node didn't answer: it may have
// the transaction, which is sent again later (chain_evm_again.go).
func (e *EthEngine) sendSigned(tx map[string]string, key *btcec.PrivateKey, before func(hash string) error) (string, error) {
	if e.sol != nil {
		return e.solSend(tx, key, before)
	}
	from := tx["from"]
	nonce, err := e.nextNonce(from)
	if err != nil {
		return "", err
	}
	// The sender may have worked out the fee already (wallet_send.go).
	tip, maxFee := hexBig(tx["maxPriorityFeePerGas"]), hexBig(tx["maxFeePerGas"])
	if tx["maxFeePerGas"] == "" {
		if tip, maxFee, err = e.feeCaps(); err != nil {
			return "", err
		}
	}
	to := hexBytes(tx["to"]) // empty: a new contract
	if len(to) != 20 && len(to) != 0 {
		return "", errors.New("sending to an address that isn't 20 bytes")
	}
	value := big.NewInt(0)
	if v := tx["value"]; v != "" {
		value = hexBig(v)
	}
	fields := [][]byte{
		rlpInt(e.chainID), rlpInt(new(big.Int).SetUint64(nonce)), rlpInt(tip), rlpInt(maxFee), rlpInt(hexBig(tx["gas"])),
		rlpBytes(to), rlpInt(value), rlpBytes(hexBytes(tx["data"])), rlpList(),
	}
	digest := keccak([]byte{0x02}, rlpList(fields...))
	sig := signDigest(key, digest) // r || s || v (27 or 28)
	yParity := new(big.Int).SetInt64(int64(sig[64]) - 27)
	signed := append(fields,
		rlpInt(yParity),
		rlpInt(new(big.Int).SetBytes(sig[0:32])),
		rlpInt(new(big.Int).SetBytes(sig[32:64])))
	rawTx := append([]byte{0x02}, rlpList(signed...)...)
	raw := "0x" + hex.EncodeToString(rawTx)
	t := readSent(raw)
	if left, err := e.free(from); err != nil {
		return "", err
	} else if bal := e.balance(from); left.Cmp(t.cost) < 0 && bal.Cmp(t.cost) >= 0 {
		return "", errPromised
	}
	e.out.keep(t)
	if before != nil {
		if err := before(t.hash); err != nil {
			e.out.drop(t.hash)
			return "", err
		}
	}
	hash, err := e.callStr("eth_sendRawTransaction", raw)
	if nodeQuiet(err) {
		return t.hash, err
	}
	if err == nil && !strings.EqualFold(hash, t.hash) {
		err = fmt.Errorf("the node returned hash %s for transaction %s", hash, t.hash)
	}
	if err != nil {
		e.out.drop(t.hash)
		return "", err
	}
	e.reads().forget() // what this program reads next should include it
	return hash, nil
}

// tipMost is the most a transaction adds for whoever makes the block, whatever
// the node suggests: 300 gwei. (The base fee is the network's own, so a node
// can't make a wallet pay too much of that.)
var tipMost = big.NewInt(300_000_000_000)

// feeCaps is what a transaction sent now offers per unit of gas: the tip is
// what the node suggests, but at least what its plain gas price leaves above
// the base fee (some networks, such as BNB Chain, have no base fee and a
// minimum gas price), never zero, and at least minTip on a public network; the
// most is twice the base fee plus the tip. The sender pays the base fee plus the tip; the most has to be there.
func (e *EthEngine) feeCaps() (tip, maxFee *big.Int, err error) {
	raw, err := e.call("eth_getBlockByNumber", "latest", false)
	if err != nil {
		return nil, nil, err
	}
	var blk struct{ BaseFeePerGas string }
	if err := json.Unmarshal(raw, &blk); err != nil {
		return nil, nil, err
	}
	base := hexBig(blk.BaseFeePerGas)
	tip = big.NewInt(0)
	if t, err := e.callStr("eth_maxPriorityFeePerGas"); err == nil {
		tip = hexBig(t)
	}
	if g, err := e.callStr("eth_gasPrice"); err == nil {
		if left := new(big.Int).Sub(hexBig(g), base); left.Cmp(tip) > 0 {
			tip = left
		}
	}
	if tip.Sign() == 0 {
		tip = big.NewInt(1_000_000_000) // 1 gwei
	}
	if e.public && tip.Cmp(minTip) < 0 {
		tip = new(big.Int).Set(minTip)
	}
	if tip.Cmp(tipMost) > 0 {
		tip = new(big.Int).Set(tipMost)
	}
	return tip, new(big.Int).Add(new(big.Int).Mul(base, big.NewInt(2)), tip), nil
}

// baseSepolia is Base's test network. On Base a transaction also pays for
// being written to Ethereum, on top of its gas.
const baseSepolia = 84532

// postingFee is at most what that costs for a plain payment, with room for it
// to double before the payment is in a block; 0 on the other networks. The
// amount comes from Base's own fee contract.
func (e *EthEngine) postingFee() *big.Int {
	if !e.public || e.chainID == nil || e.chainID.Int64() != baseSepolia {
		return big.NewInt(0)
	}
	s, err := e.callStr("eth_call", map[string]string{"to": "0x420000000000000000000000000000000000000f",
		"data": calldata("getL1FeeUpperBound(uint256)", wordU(200))}, "latest")
	if err != nil {
		return big.NewInt(0)
	}
	return new(big.Int).Mul(hexBig(s), big.NewInt(2))
}

// signerFor is the key to sign a transaction from addr with, when this
// engine signs locally (nil: let the node send it).
func (e *EthEngine) signerFor(addr string) *btcec.PrivateKey {
	if !e.signLocal || e.signer == nil {
		return nil
	}
	return e.signer(addr)
}
