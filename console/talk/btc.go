package talk

import (
	"github.com/btcsuite/btcd/wire"
)

//
// Byte fields travel as base64 (Go's JSON default). Every signature is
// checked by the side that receives it before it is used or acted on.

// Opening a vault. The user only broadcasts the deposit after holding the
// exchange's signatures on the exit request, the pay-back and state #0.
type OpenKeysReq struct {
	Account, Chain   string
	UserPub, UserPay []byte
	// A hidden-key vault (rules/vault_btc_hidden.go): the user's public key chain instead of
	// UserPub, and two more new addresses (exit request anchor, penalty sweep).
	Hidden                bool   `json:",omitempty"`
	UserChain             []byte `json:",omitempty"`
	UserAnchor, UserSweep []byte `json:",omitempty"`
	NoDust                bool   `json:",omitempty"` // the wallet knows OpenKeysResp.NoDust
}
type OpenKeysResp struct {
	VaultID          string
	ExchPub, ExchPay []byte
	Delay, D2        int64
	Anchors          bool   // the exit request has a small output for each side, to speed it up (nodes/btc_fees.go)
	MuSig2           bool   // the vault output has both keys combined (MuSig2), so settling looks like a normal payment (rules/vault_btc_musig.go)
	Hidden           bool   `json:",omitempty"` // a hidden-key vault: ExchChain instead of ExchPub
	ExchChain        []byte `json:",omitempty"`
	NoDust           bool   `json:",omitempty"` // a tiny share of the exchange goes to the user, so every state can be published (VaultDef.split)
}
type OpenStartReq struct {
	VaultID string
	Amt     int64
	FundOut wire.OutPoint
	UHash   []byte
}
type OpenStartResp struct {
	ExitSig, RefundSig, RHash, ExchSigU []byte
}
type OpenFinishReq struct {
	VaultID                      string
	ExitSig, RefundSig, UserSigE []byte
}

// An order. The exchange signs the user's copy of the new state first; the
// user then signs the exchange's copy and hands over its secret for the old
// state; the exchange answers with its own old secret.
type OrderReq struct {
	VaultID string
	Side    string
	Sats    int64
	UHash   []byte
	Fee     int64 `json:",omitempty"` // the rate the wallet agreed to (exchange/fee.go)
}
type StateOffer struct {
	Index              int
	Label              string
	UserSats, ExchSats int64
	RHash, ExchSigU    []byte
	Price              int64 `json:",omitempty"` // "Trade now": the price used (only for the wallet's chart)
}
type CommitReq struct {
	VaultID     string
	Index       int
	UserSigE    []byte
	USecretPrev []byte
}
type CommitResp struct {
	RSecretPrev []byte
	CashCents   int64
}

// DropReq gives up on an offer the wallet won't finish (wallet/finish.go).
type DropReq struct {
	Chain, VaultID string
	USecret        []byte `json:",omitempty"` // Bitcoin/Litecoin: the wallet's secret for the offered state, so its copy of it is worthless
}

// Settling. On a MuSig2 vault (rules/vault_btc_musig.go) the wallet sends a fresh public nonce
// and the exchange answers with its own and its partial signature; older
// vaults use the exchange's script-path signature (ExchSig).
type SettleReq struct {
	VaultID   string
	UserNonce []byte `json:",omitempty"`
}
type SettleResp struct {
	ExchSig                []byte
	ExchNonce, ExchPartial []byte `json:",omitempty"`
}

// Adding exchange coins (a splice). The old state's secrets are only swapped
// once the splice has confirmed (CapacityFinish): until then the old vault
// output could still be the one that ends up on the chain.
type CapacityReq struct {
	VaultID   string
	Sats      int64
	UHash     []byte
	UserNonce []byte `json:",omitempty"` // MuSig2 vaults: for the splice's key-path signature
	Proto     int    `json:",omitempty"` // SafeProto (wallet/finish.go)
}

// CapacityOffer has the exchange's signatures on everything that would follow
// the splice, but not the ones that send it: those it adds itself once the
// wallet has signed (CapacityCommitReq).
type CapacityOffer struct {
	SpliceTx                  string // without signatures
	Prevouts                  []SpliceIn
	ExitSig, RefundSig, RHash []byte
	ExchSigU                  []byte
	State                     StateOffer
	SpliceNonce               []byte `json:",omitempty"` // MuSig2 vaults: the exchange's public nonce for the splice
}
type CapacityCommitReq struct {
	VaultID                                 string
	SpliceSig, ExitSig, RefundSig, UserSigE []byte
	SplicePartial                           []byte `json:",omitempty"` // MuSig2 vaults, instead of SpliceSig
}
type CapacityFinishReq struct {
	VaultID     string
	USecretPrev []byte
}

type CashReq struct{ Account string }
type CashResp struct {
	CashCents int64
	Seq       int64 // how many times the cash has changed (exchange/reserves.go)
	Added     int64 `json:",omitempty"` // /v1/cash: how much was added
	Hold      int64 `json:",omitempty"` // what the account's orders and unfinished buys set aside
}

type AdminReq struct {
	Chain, Mode string
	Price       int64 // millionths of a dollar per coin (basics/price.go); 0 = unchanged
}

type Empty struct{}

// SpliceIn is one of the exchange's wallet coins going into a splice.
type SpliceIn struct {
	Op     wire.OutPoint
	Amt    int64
	Script []byte
}
