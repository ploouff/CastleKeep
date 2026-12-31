package talk

import (
	"github.com/btcsuite/btcd/wire"
)

type DefRec struct {
	User, Exch, UserPay, ExchPay []byte
	Delay, D2                    int64
	Anchors                      bool `json:",omitempty"`
	MuSig2                       bool `json:",omitempty"`
	NoDust                       bool `json:",omitempty"`
	// hidden-key vaults (rules/vault_btc_hidden.go)
	Hidden                bool   `json:",omitempty"`
	UserChain, ExchChain  []byte `json:",omitempty"`
	UserAnchor, UserSweep []byte `json:",omitempty"`
}

type GenRec struct {
	Out                                        wire.OutPoint
	Amt, UserDep, ExchDep                      int64
	ExitSigU, ExitSigX, RefundSigU, RefundSigX []byte
}

type StateRec struct {
	Index, Gen                                         int
	Label                                              string
	UserSats, ExchSats                                 int64
	RHash, UHash, UserSigE, ExchSigU, RSecret, USecret []byte
	Revoked                                            bool
}

type EthStateRec struct {
	Index              int
	Label              string
	UserSats, ExchSats int64
	Height             int64
	UserSig, ExchSig   []byte
}
