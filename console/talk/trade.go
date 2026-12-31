package talk

import (
	"castlekeep-console/basics"
)

// SafeProto says a wallet takes the exchange's signature on an EVM chain with
// the answer to its own (never before), and the exchange's part of a splice
// once it has signed itself. An older one is asked to update.
const SafeProto = 2

// SwapProto says a wallet can sign a swap's selling side first (exchange/swap.go).
const SwapProto = 3

// CentProto says a wallet rounds a trade's cents the way the exchange does
// (TradeCost), and checks what it says a fill comes to.
const CentProto = 4

const OldWallet = "This wallet is older than the exchange. Reload the page, or update your wallet or the extension, and try again."

const NoCapacity = "No buying capacity is being added."

// CapacityFailed is the exchange's answer when its deposit didn't make it.
const CapacityFailed = "The exchange's deposit failed."

// CapacityWaits is its answer while the deposit waits for a block.
const CapacityWaits = "The exchange's deposit hasn't confirmed yet."

// AlreadyOpen is its answer when asked to register a vault it knows.
const AlreadyOpen = "This vault is already registered."

// PaysSide: the user pays cash on this side of a trade.
func PaysSide(side string) bool { return side == "buy" || side == "fill-buy" || side == "swap-buy" }

// VaultKey names a vault on any chain.
func VaultKey(chain, id string) string { return chain + "/" + id }

// FeeHeld: the fee for buying capacity would come out of coins the user's
// orders have set aside.
const FeeHeld = "The fee comes out of your share of the vault, and your orders in the order book need all of that. Cancel an order first."

// CouldntSave: the trade is recorded but isn't in the file, so the wallet
// doesn't get the answer yet. It asks again.
func CouldntSave() error {
	return basics.UserErr("The exchange couldn't save the trade yet, so it hasn't answered it.")
}

type SwapLeg struct {
	Chain, VaultID string
	UHash          []byte // Bitcoin/Litecoin: hash of the wallet's secret for the new state
}
type SwapReq struct {
	Account  string
	From, To SwapLeg
	Sats     int64
	Proto    int `json:",omitempty"` // CentProto (wallet/finish.go)
	// The prices the wallet expects (from /v1/info, millionths of a dollar).
	// If either has moved since, the exchange refuses before preparing
	// anything (SwapMoved) and the wallet asks again. 0 = a wallet made when
	// prices were whole dollars, which is refused.
	PriceFrom, PriceTo int64
	// Paying with dollars: exactly this much of To. Sats must be what it
	// costs at PriceTo. 0: as much as the money from the sale buys.
	Got int64 `json:",omitempty"`
	Fee int64 `json:",omitempty"` // the rate the wallet agreed to (exchange/fee.go)
}
type SwapOfferLeg struct {
	UTXO *StateOffer
	Eth  *EthStateOffer
}
type SwapResp struct {
	Sell, Buy          SwapOfferLeg
	Got, Proceeds      int64 // coin bought; cents from the sale
	PriceFrom, PriceTo int64
	// The wallet has too little cash to buy first: the selling side goes
	// first, and Buy comes without the exchange's signature (swapBuy).
	SellFirst bool `json:",omitempty"`
}

// SwapBuyReq asks for the exchange's signature on a swap's buying side, once
// the selling side is signed (Bitcoin/Litecoin; on an EVM chain it's the
// answer to the wallet's own, as always).
type SwapBuyReq struct {
	Account, Chain, VaultID string
	Index                   int
}
type SwapBuyResp struct{ ExchSigU []byte }

// SaleFirst is the exchange's answer to a wallet that wants the coins before
// it has signed the sale that pays for them.
const SaleFirst = "The selling side comes first: it pays for this."

// NewSale names an offer that pays for another one: a swap's selling side. Each
// has its own name. (They used to be called after the vault and the number of
// the new state. A wallet could then drop the offer and sign a much smaller
// sale in its place, with the same number, for the same coins.)
func NewSale() string { return "sale " + basics.NewID() }

// SwapMoved is the exchange's answer when a price moved between the wallet's
// look at it and the swap; the wallet asks for the prices again.
const SwapMoved = "A price moved while the swap was being prepared. Try again."
