package main

// Dollars in a vault: using them. (chain_evm_dollars.go has the contract.)
//
// A dollar vault is like any other: a split both sides sign, settling with
// both signatures, and an exit window the user can start alone. So these are
// the usual steps with other names:
//
//   - Moving money in is buying dollars with the cash at the exchange, at $1:
//     a one-step buy (wallet_buy.go). The exchange puts its own dollars into
//     the vault, then one new split hands them over and takes the cash. A new
//     vault may start empty, or with the dollars in the user's own wallet.
//   - Moving money out is selling them for cash: one new split, at once.
//   - Buying a coin with them is a swap (vault_swap.go) from the dollar vault
//     to the coin's vault, for an exact amount of the coin. Selling a coin
//     into the vault is a swap the other way.
//   - Settling or leaving the vault pays the dollars to the user's own address.
//
// Dollars have no order book, price chart or market maker, and moving them
// costs no fee. Amounts are whole cents. Limit orders use the cash at the
// exchange, not the dollars in the vault.
//
// Test networks only. Not audited.

import (
	"fmt"
	"math/big"
)

// wholeCents: dollars only move in whole cents, so no fraction gets lost.
func wholeCents(chain string, sats int64) error {
	if chain == usdID && sats%usdCent != 0 {
		return userErr("Dollars move in whole cents.")
	}
	return nil
}

// addRange is the least and the most the exchange locks in a vault per request.
func addRange(chain string) (least, most int64) {
	if chain == usdID {
		return usdCent, 100_000 * unit
	}
	return buyAddLeast, buyAddMost
}

// addFee is the exchange's fee for that. Moving dollars costs none.
func addFee(chain string, sats int64) int64 {
	if chain == usdID {
		return 0
	}
	return capacityFee(sats)
}

// ready: the vault can take part in a trade right now.
func (o *buyVault) ready() bool {
	return o.open && o.leaving == "" && o.fault == "" && o.why == "" && !o.block && !o.unfinished && o.pending == 0
}

// payFrom says what's wrong with paying from the dollar vault, "" if nothing
// is; busy: it passes by itself.
func (o *buyVault) payFrom() (why string, busy bool) {
	switch {
	case !o.open:
		return "You have no dollars in a vault. Move some in first.", false
	case o.leaving != "":
		return "Your dollar vault is closing.", false
	case o.fault != "":
		return "Your dollar vault has a problem: " + dot(o.fault) + " Request an exit.", false
	case !o.ready():
		return "Your dollar vault is waiting for a block.", true
	}
	return "", false
}

// usdGas checks that the wallet can pay the network for opening a dollar vault
// and, if needed, leaving it alone (w.mu held).
func (w *Wallet) usdGas(we *wEth) error {
	_, maxFee, err := we.c.feeCaps()
	if err != nil {
		return userErr("Couldn't ask the network for its fees. Try again in a moment.")
	}
	gas := new(big.Int).Mul(big.NewInt(buyGas), maxFee)
	gas.Add(gas, new(big.Int).Mul(we.c.postingFee(), big.NewInt(4)))
	bal, err := we.c.free(we.addr)
	if err != nil {
		return userErr("Couldn't ask the network for your balance. Try again in a moment.")
	}
	if bal.Cmp(gas) < 0 {
		return userErr("You need a little test ETH in your wallet first, for Ethereum's network fees: up to %s. It holds %s.", fmtCoin(fromWei(gas)+1, "ETH"), fmtCoin(fromWei(bal), "ETH"))
	}
	return nil
}

// SellToDollars sells a coin and has the money in the dollar vault. With room
// there it's one swap. Otherwise the coin is sold for cash now, at the price
// now, and the cash then moves into the vault by itself.
func (w *Wallet) SellToDollars(chain string, sats int64) (string, error) {
	if chain == usdID {
		return "", userErr("Pick a coin to sell.")
	}
	var info InfoResp
	if err := w.look("/v1/info", InfoReq{chain}, &info); err != nil {
		return "", err
	}
	w.mu.Lock()
	if w.evm[usdID] == nil {
		w.mu.Unlock()
		return "", userErr("There are no dollar vaults here.")
	}
	t := w.tickerOf(chain)
	o := w.buyLookVault(usdID)
	w.mu.Unlock()
	if o.ready() && sats > 0 && o.exch/usdCent > orderCost(sats, info.Price+info.Price/50) { // (the price can move on the way)
		if err := w.Swap(chain, usdID, sats); err != nil {
			return "", err
		}
		return "Sold " + fmtCoin(sats, t) + ". The dollars are in your vault", nil
	}
	var err error
	if isEVM(chain) {
		err = w.EthOrder(chain, "sell", sats)
	} else {
		err = w.Order(chain, "sell", sats)
	}
	if err != nil {
		return "", err
	}
	var cents int64
	w.mu.Lock()
	for f, i := w.first(), len(w.first().hist)-1; i >= 0; i-- {
		if e := f.hist[i]; e.Chain == chain && e.Kind == "sell" {
			cents = e.Cents
			break
		}
	}
	w.mu.Unlock()
	sold := fmt.Sprintf("Sold %s for %s", fmtCoin(sats, t), fmtCash(cents))
	if _, err := w.Buy(usdID, cents*usdCent, 0); err != nil {
		return sold + ". The money is on the exchange, not in your vault yet: " + err.Error(), nil
	}
	return sold + ". The money is moving into your vault", nil
}

// usdInfo is what the page knows about dollars.
func usdInfo(eth ChainInfo) ChainInfo {
	c := usdChain()
	i := eth
	i.ID, i.Name, i.Ticker, i.Color, i.Badge = c.ID, c.Name, c.Ticker, c.Color, c.Badge
	i.DefaultLock, i.DefaultOrder = "100", "100"
	where := "a local Ethereum test chain"
	if eth.Public {
		where = "Ethereum's Sepolia test network"
	}
	i.Model = "Test dollars in a smart contract on " + where + " (CastleVaultUSD). The rules are the same as for every other vault: both sides sign every split, a newer one always beats an older one, and you can get your share out without the exchange. The dollars are a made-up test token, worth nothing."
	return i
}
