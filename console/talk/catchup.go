package talk

// AskShow is the refusal that makes a wallet show what it has.
const AskShow = "The exchange was put back from an older copy of its records. Your wallet is showing it your newest balance: try again in a moment."

// ShowReq is what a wallet has of a vault: everything from the exchange's
// newest state on.
type ShowReq struct {
	Account, Chain, VaultID string
	Gens                    []GenRec      `json:",omitempty"` // Bitcoin and Litecoin: every vault output
	States                  []StateRec    `json:",omitempty"`
	Splice                  string        `json:",omitempty"` // the last buying capacity, if the old state's secrets aren't swapped yet
	EVM                     []EthStateRec `json:",omitempty"`
}

type ShowResp struct {
	Took       int  // how many states the exchange didn't have
	SettleOnly bool `json:",omitempty"`
}

// LookReq asks for what the wallet may be missing: the newest state of a
// vault and everything since state number Have, or (without a VaultID) the
// account's open vaults on a coin.
type LookReq struct {
	Account, Chain string
	VaultID        string `json:",omitempty"`
	Have           int    // the wallet's newest state, -1 for none
	Gens           int    // how many vault outputs it knows (Bitcoin and Litecoin)
	Owner          string `json:",omitempty"` // the wallet's EVM address, to find vaults the exchange hasn't registered
}

type LookResp struct {
	Vaults []string `json:",omitempty"` // without a VaultID: the open ones, and closed ones with a share still to collect (shareWaits)
	Index  int      // the vault's newest state, -1 for none
	// Bitcoin and Litecoin
	Def    *DefRec    `json:",omitempty"` // the vault's keys and addresses (Have = -1)
	Gens   []GenRec   `json:",omitempty"` // the vault outputs the wallet doesn't know
	States []StateRec `json:",omitempty"` // from state Have on
	Splice string     `json:",omitempty"` // the last buying capacity, if the old state's secrets aren't swapped yet
	Offer  []byte     `json:",omitempty"` // the hash of the wallet's secret in an offer that is still out (EVM: OfferMark)
	Given  [][]byte   `json:",omitempty"` // the wallet's secrets in offers it gave up after the newest state
	// EVM chains
	New  []string      `json:",omitempty"` // without a VaultID: open vaults of Owner with this exchange that aren't registered yet
	More bool          `json:",omitempty"` // there are more to look at: ask again
	EVM  []EthStateRec `json:",omitempty"`
	Fund int64         `json:",omitempty"` // buying capacity the exchange has sent to this vault that isn't in a state yet
	Exch []byte        `json:",omitempty"` // a quantum-resistant vault: the exchange's one-time key
	// The exchange was put back from an older copy and asks what the wallet has (exchange/put_back.go)
	PutBack bool `json:",omitempty"`
}

// UnknownVault: the exchange hasn't registered it. (Any other no, such as
// "offline" or "your clock is off", says nothing about the vault.)
const UnknownVault = "Unknown vault."
