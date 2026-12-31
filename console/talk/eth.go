package talk

type EthInfoResp struct {
	ExchAddr  string
	ExitDelay int64
	PQ        string `json:",omitempty"` // the exchange's quantum-resistant contract (wallet/eth_quantum.go)
	Contract  string `json:",omitempty"` // the exchange's ordinary contract
}
type EthChainReq struct{ Chain string } // empty: Ethereum
type EthOpenReq struct {
	Account, VaultID string
	Chain            string
	Claim            []byte `json:",omitempty"` // the vault owner's EVM signature on ClaimDigest (nodes/evm_client.go)
}
type EthStateOffer struct {
	VaultID            string
	Nonce              int
	Label              string
	UserSats, ExchSats int64
	Price              int64  `json:",omitempty"` // "Trade now": the price used (only for the wallet's chart)
	Ask                string `json:",omitempty"` // buying capacity: the wallet's own signature (hex) from when it asked for it
}
type EthCommitReq struct {
	VaultID string
	Nonce   int
	UserSig []byte
	Chain   string
}
type EthCommitResp struct {
	ExchSig   []byte
	CashCents int64
}
type EthOrderReq struct {
	VaultID, Side string
	Sats          int64
	Chain         string
	Fee           int64 `json:",omitempty"` // the rate the wallet agreed to (exchange/fee.go)
}
type EthCapacityReq struct {
	VaultID string
	Sats    int64
	Chain   string
	Ask     []byte `json:",omitempty"` // the wallet's signature on what it asks for (capAsk)
}
type EthSettleReq struct {
	VaultID string
	UserSig []byte `json:",omitempty"` // from older wallets: on the settle message for the latest state
	Chain   string
}
type EthSettleResp struct{ ExchSig []byte }

type EthBookReq struct{ Account, Chain string }
type EthBookResp struct {
	Key      []byte // the new book's key, for open()
	Contract string // the exchange's CastleVaultPQ
}
type EthPagesReq struct{ Account, Chain, VaultID string }
type EthPagesResp struct{ UserMax int } // -1: none seen
