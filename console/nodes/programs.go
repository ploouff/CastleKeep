package nodes

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
)

type ChainStatus struct {
	ID, RPC, Progress string
	Ready             bool
	Network           string       // "" (private regtest) or "signet"
	Eth               *EthEndpoint // Ethereum only: node, contract and exit window
	Gateway           string       `json:",omitempty"` // Bitcoin/Litecoin: the node through the chains program (exchange/shared.go), e.g. /rpc/btc
	Shared            bool         `json:",omitempty"` // the chains program is on a shared server: use the gateway
	Index             bool         `json:",omitempty"` // the node has an address index, so a wallet finds coins sent to it
}

// FaucetFor is a faucet for each public test network that, when checked on
// 2026-12-07, could pay the exchange's address without the address holding
// any real coins. Base's needs a free Coinbase sign-in (not checked past
// that), and Avalanche's a free Builder Hub sign-in; it pays the console's
// own wallet, so the coins then have to be sent on. Every Amoy and BNB Chain
// testnet faucet tried wanted a balance on the real network, so those have
// none. Faucets change: the admin page only links to them.
var FaucetFor = map[string]string{
	"btc":  "https://bitcoinsignetfaucet.com/",
	"eth":  "https://sepolia-faucet.pk910.de/",
	"base": "https://portal.cdp.coinbase.com/products/faucet",
	"avax": "https://build.avax.network/console/primary-network/faucet",
	"sol":  "https://faucet.solana.com/",
}

// SignetExplorer is a block explorer for Bitcoin's public signet.
const SignetExplorer = "https://mempool.space/signet"

// HeightAsk is one node to ask for its newest block.
type HeightAsk struct {
	ID     string
	Public bool
	Get    func() (int64, error)
}

func (c *ChainConn) HeightAsk(id string, cfg UTXOConfig) HeightAsk {
	return HeightAsk{id, cfg.Network == "signet", func() (int64, error) { return c.RPC.GetBlockCount() }}
}

func (e *EthEngine) HeightAsk(id string) HeightAsk {
	return HeightAsk{id, e.Public, func() (int64, error) {
		if e.Sol != nil {
			raw, err := e.rpc("getSlot", []any{map[string]string{"commitment": e.Sol.Node.Level()}})
			if err != nil {
				return 0, err
			}
			return strconv.ParseInt(string(raw), 10, 64)
		}
		raw, err := e.rpc("eth_blockNumber", []any{})
		if err != nil {
			return 0, err
		}
		var hexN string
		if err := json.Unmarshal(raw, &hexN); err != nil {
			return 0, err
		}
		return strconv.ParseInt(strings.TrimPrefix(hexN, "0x"), 16, 64)
	}}
}

// ChainName is a chain's name for messages.
func ChainName(id string) string {
	switch id {
	case "btc":
		return "Bitcoin"
	case "ltc":
		return "Litecoin"
	}
	if c, ok := EVMByID(id); ok {
		return c.Name
	}
	return id
}

// StarterLocal lets tests, or a try by hand with CASTLEKEEP_STARTER_LOCAL=1,
// use starter coins on private test chains (which have their own faucet, so
// the exchange refuses there otherwise).
var StarterLocal = os.Getenv("CASTLEKEEP_STARTER_LOCAL") == "1"
