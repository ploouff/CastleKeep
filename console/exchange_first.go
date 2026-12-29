package main

// First coins (separate programs + browser wallet): opening a vault takes a
// little of the coin itself, for the deposit and the network's fees, and a new
// wallet has none. When it buys, the exchange sends it that little bit first
// and takes the price out of its cash, so nobody needs a faucet. It's a
// purchase, not a gift like starter coins (exchange_starter.go): the coins cost
// what they're worth plus the network fee of sending them, and nothing on top.
//
// The wallet names the most it pays and a Ref of its own. The same Ref always
// gets the same answer, so asking again after a lost answer costs nothing. The
// exchange notes a payment as soon as it's sent; if it stops in between, the
// coins are sent without having been paid for, never the other way round.
// Test networks only. Not audited.

import (
	"encoding/hex"
	"fmt"
	"math/big"
	"time"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

const (
	firstLeast  = 1000       // the least sent at once (0.00001)
	firstMost   = 10_000_000 // and the most (0.1), if they aren't worth more than firstWorth
	firstWorth  = 1_000_00   // cents. They're sold without a trading fee, for opening a vault, not for trading
	firstPerDay = 5          // how often a wallet can have them on one network in a day
	firstKeep   = 7 * 24 * time.Hour
)

// firstCoin is the coin that opening a vault of chain takes: for dollars it's
// their network's own.
func firstCoin(chain string) string { return netOf(chain) }

// firstTop is the most sent at once at this price.
func firstTop(price int64) int64 {
	return max(firstLeast, min(firstMost, coinsFor(firstWorth, price)))
}

// firstPay is one payment (saved).
type firstPay struct {
	Chain, Account, Ref, Day string
	T, Sats, Cents, Price    int64
	Tx                       string
	Op                       wire.OutPoint // Bitcoin, Litecoin: the coin paid to the wallet
}

// Messages. Chain is the vault's: the coins sent are firstCoin(Chain)'s.
type FirstInfoReq struct{ Chain string }
type FirstInfoResp struct {
	On    bool
	Price int64 // of the coin that's sent
	Fee   int64 // what sending costs on its network, in the coin; it's part of the price
	Most  int64 // the most sent at once
}
type FirstReq struct {
	Account, Chain, Ref string
	Sats                int64
	MaxCents            int64  // the most the wallet pays for them, with the fee
	Script              []byte `json:",omitempty"` // Bitcoin, Litecoin: where to pay
	Addr                string `json:",omitempty"` // the others
}
type FirstResp struct {
	Sats, Cents, Price int64
	Tx                 string
	Op                 wire.OutPoint
}

// firstFee is about what sending coins costs the exchange (x.mu held).
func (x *Exchange) firstFee(coin string) (int64, error) {
	if xe := x.evm[coin]; xe != nil {
		if xe.c.sol != nil {
			return solUnits(solSignFee), nil
		}
		tip, most, err := xe.c.feeCaps() // most = twice the base fee + tip
		if err != nil {
			return 0, err
		}
		wei := new(big.Int).Add(most, tip)
		wei.Mul(wei, big.NewInt(21_000/2))
		return fromWei(wei.Add(wei, xe.c.postingFee())) + 1, nil
	}
	return x.chains[coin].c.feeFor(int64(childOverheadB + 2*childOutputVB + 58)), nil
}

func (x *Exchange) firstInfo(r FirstInfoReq) (FirstInfoResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	coin := firstCoin(r.Chain)
	if !x.knownChain(r.Chain) || !x.knownChain(coin) || x.modeOf(r.Chain) == "offline" {
		return FirstInfoResp{}, nil
	}
	price, ticker, err := x.priceOf(coin)
	if err != nil || price <= 0 || x.priceFresh(coin, ticker) != nil {
		return FirstInfoResp{}, nil
	}
	fee, err := x.firstFee(coin)
	if err != nil {
		return FirstInfoResp{}, nil
	}
	return FirstInfoResp{On: true, Price: price, Fee: fee, Most: firstTop(price)}, nil
}

// firstVault: the account has a vault of chain that isn't closed (x.mu held).
func (x *Exchange) firstVault(acct, chain string) bool {
	if xe := x.evm[chain]; xe != nil {
		for _, v := range xe.vaults {
			if v.account == acct && !v.closed {
				return true
			}
		}
	}
	for _, v := range x.vaults { // (one without a deposit is only an offer)
		if v.chain == chain && v.account == acct && v.closed == "" && len(v.gens) > 0 && x.chains[chain] != nil && x.chains[chain].c.isSeenID(v.gen().vaultOut) {
			return true
		}
	}
	return false
}

// first sends a wallet its first coins and takes their price from its cash.
func (x *Exchange) first(r FirstReq) (FirstResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	coin := firstCoin(r.Chain)
	if !x.knownChain(r.Chain) || !x.knownChain(coin) {
		return FirstResp{}, userErr("Unknown chain.")
	}
	if len(r.Ref) < 16 || len(r.Ref) > 64 {
		return FirstResp{}, userErr("That request has no number of its own.")
	}
	n, day := 0, today()
	for _, f := range x.firsts {
		if f.Account != r.Account || f.Chain != r.Chain {
			continue
		}
		if f.Ref == r.Ref { // the answer got lost
			return FirstResp{f.Sats, f.Cents, f.Price, f.Tx, f.Op}, nil
		}
		if f.Day == day {
			n++
		}
	}
	price, ticker, err := x.priceOf(coin)
	switch {
	case err != nil:
		return FirstResp{}, err
	case x.modeOf(r.Chain) == "offline" || x.modeOf(coin) == "offline":
		return FirstResp{}, userErr("The exchange is offline and isn't accepting orders.")
	case price <= 0:
		return FirstResp{}, userErr("There's no price for this coin yet.")
	case r.Sats < firstLeast || r.Sats > firstTop(price):
		return FirstResp{}, userErr("The exchange sends between %s and %s as first coins.", fmtCoin(firstLeast, ticker), fmtCoin(firstTop(price), ticker))
	case x.priceFresh(coin, ticker) != nil:
		return FirstResp{}, x.priceFresh(coin, ticker)
	case x.firstVault(r.Account, r.Chain):
		return FirstResp{}, userErr("First coins are for opening a vault, and you have one.")
	case n >= firstPerDay:
		return FirstResp{}, userErr("You've had first coins %d times today. Try again tomorrow, or send some %s to your wallet.", n, ticker)
	}
	fee, err := x.firstFee(coin)
	if err != nil {
		return FirstResp{}, userErr("Couldn't ask the network for its fees. Try again in a moment.")
	}
	cents := tradeCost(true, r.Sats+fee, price)
	if cents > r.MaxCents {
		return FirstResp{}, userErr("Your first %s costs %s now, more than the %s it was. Try again.", ticker, fmtCash(cents), fmtCash(r.MaxCents))
	}
	if free := x.cash[r.Account] - x.cashReserved(r.Account) - x.cashHeld(r.Account, "", false); cents > free {
		return FirstResp{}, userErr("Your first %s costs %s, and you have %s of cash free.", ticker, fmtCash(cents), fmtCash(max(0, free)))
	}
	var p StarterResp
	if xe := x.evm[coin]; xe != nil {
		p, err = x.starterEVM(xe, r.Addr, r.Sats, "first coins")
	} else {
		p, err = x.starterUTXO(x.chains[coin], r.Script, r.Sats, "first coins")
	}
	if err != nil {
		return FirstResp{}, err
	}
	x.cashMove(r.Account, -cents)
	now := time.Now()
	keep := x.firsts[:0]
	for _, f := range x.firsts {
		if now.Unix()-f.T < int64(firstKeep/time.Second) {
			keep = append(keep, f)
		}
	}
	x.firsts = append(keep, firstPay{Chain: r.Chain, Account: r.Account, Ref: r.Ref, Day: day, T: now.Unix(),
		Sats: r.Sats, Cents: cents, Price: price, Tx: p.Tx, Op: p.Op})
	x.save()
	return FirstResp{r.Sats, cents, price, p.Tx, p.Op}, nil
}

// ------------------------------------------------------------------ the wallet

// firstPlan is what first coins for this vault come to: how many, and what for.
// 0 if the exchange doesn't sell them (an older one, or more than it sends).
// (w.mu held.)
func (w *Wallet) firstPlan(chain string, r buyRoom) (sats, cents int64) {
	if r.short() == 0 || r.soon > 0 {
		return 0, 0
	}
	var i FirstInfoResp
	if w.look("/v1/first/info", FirstInfoReq{chain}, &i) != nil || !i.On || i.Price <= 0 {
		return 0, 0
	}
	const step = 1000
	sats = (r.lock + r.next - r.have + step - 1) / step * step
	if sats = max(sats, firstLeast); sats > i.Most {
		return 0, 0
	}
	return sats, tradeCost(true, sats+i.Fee, i.Price)
}

// firstGet asks for the first coins, again if the answer didn't arrive.
func (w *Wallet) firstGet(chain string, b *wBuy) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	req := FirstReq{Account: w.Account, Chain: chain, Ref: b.FirstRef, Sats: b.First, MaxCents: b.FirstMost}
	var wc *wChain
	if we := w.evm[chain]; we != nil {
		req.Addr = we.addr
	} else {
		var err error
		if wc, err = w.chain(chain); err != nil {
			return err
		}
		if b.FirstTo == nil { // (the same address each time it asks)
			b.FirstTo = wc.hd.receive()
		}
		req.Script = b.FirstTo
	}
	b.FirstAsked = true
	if err := w.saveNow(); err != nil {
		return err
	}
	var p FirstResp
	if err := w.call("/v1/first", req, &p); err != nil {
		if refused(err) {
			b.FirstAsked = false
			return err
		}
		return unfinishedErr{"The exchange's answer about your first coins didn't arrive. Your wallet keeps asking.", err}
	}
	if wc != nil {
		// Only count a coin the node shows paying this wallet.
		o, err := wc.c.rpc.GetTxOut(&p.Op.Hash, p.Op.Index, true)
		if err != nil || o == nil {
			return unfinishedErr{"The exchange says it sent your first coins, but the node doesn't show them yet. Your wallet keeps looking.", fmt.Errorf("no such output")}
		}
		script, _ := hex.DecodeString(o.ScriptPubKey.Hex)
		if string(script) != string(req.Script) {
			w.buyStopped(chain, "the exchange's payment doesn't go to your wallet")
			return nil
		}
		amt, _ := btcutil.NewAmount(o.Value)
		p.Sats = int64(amt)
		wc.addCoin(p.Op, p.Sats, script)
	}
	b.FirstGot, b.FirstTx, b.FirstCents, b.FirstAsked = true, p.Tx, p.Cents, false
	w.addHist(hEntry{Kind: "buy", Chain: firstCoin(chain), Sats: p.Sats, Price: p.Price, Cents: p.Cents, Note: "first coins"})
	if p.Cents > b.FirstMost {
		w.buyStopped(chain, fmt.Sprintf("the exchange took %s for your first coins, more than the %s you agreed to", fmtCash(p.Cents), fmtCash(b.FirstMost)))
		return nil
	}
	b.Why, b.Block = "", true
	return nil
}

// firstIn: the payment of the first coins is in a block (w.mu held).
func (w *Wallet) firstIn(chain string, b *wBuy) bool {
	if we := w.evm[chain]; we != nil {
		return we.c.receipt(b.FirstTx) != 0
	}
	wc, id := w.chains[chain], (*chainhash.Hash)(nil)
	if h, err := chainhash.NewHashFromStr(b.FirstTx); err == nil {
		id = h
	}
	if wc == nil || id == nil {
		return false
	}
	n, _ := wc.c.seen(*id)
	return n > 0
}

// firstWait: the first coins are paid for. "" and no block once they can open
// the vault; otherwise what it waits for, or block for just a block. (w.mu held.)
func (w *Wallet) firstWait(chain string, b *wBuy) (why string, block bool) {
	err := w.buyCoins(chain, b.Lock)
	switch {
	case err == nil:
		return "", false
	case !w.firstIn(chain, b):
		return "", true
	}
	return dot(err.Error()) + " Your wallet keeps looking.", false
}
