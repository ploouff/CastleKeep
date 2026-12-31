package nodes

import (
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

// Confirms says how a transaction just sent gets into a block here.
func (e *EthEngine) Confirms() string {
	if e.Public {
		return "It confirms in the next block"
	}
	return "Mine a block to confirm it"
}

type evmChain struct {
	ID, Name, Ticker string
	ChainID          int64
	BlockSecs        float64
	Price            int64  // test price, whole dollars
	Color, Badge     string // for the coin icon on the pages
	Network          string // its public test network (nodes/evm_public.go)
	RPC              string // a free public node for that network
	Explorer         string // that network's block explorer
	MainID           int64  // the chain ID of its MAIN network, which is always refused
}

// EVMChains lists every EVM chain. Ethereum comes first; its node is the one
// started with -eth-rpc (or Anvil), as before.
var EVMChains = []evmChain{
	{"eth", "Ethereum", "ETH", 11155111, 12, 3000, "#627EEA", "Ξ", "Sepolia", "https://ethereum-sepolia-rpc.publicnode.com", "https://sepolia.etherscan.io", 1},
	{"pol", "Polygon", "POL", 80002, 2, 1, "#8247E5", "P", "Amoy", "https://polygon-amoy-bor-rpc.publicnode.com", "https://amoy.polygonscan.com", 137},
	{"base", "Base", "ETH", 84532, 2, 3000, "#0052FF", "B", "Base Sepolia", "https://sepolia.base.org", "https://sepolia.basescan.org", 8453},
	{"bnb", "BNB Chain", "BNB", 97, 3, 600, "#F0B90B", "BNB", "BNB Chain testnet", "https://bsc-testnet-rpc.publicnode.com", "https://testnet.bscscan.com", 56},
	{"avax", "Avalanche", "AVAX", 43113, 2, 30, "#E84142", "A", "Fuji", "https://api.avax-test.network/ext/bc/C/rpc", "https://testnet.snowtrace.io", 43114},
}

// EVMAll lists every coin that works like an EVM chain in the separate
// programs: those, and Solana (nodes/sol_engine.go). Dollars are attached with the
// network they are on.
func EVMAll() []evmChain { return append(append([]evmChain{}, EVMChains...), SolChain()) }

func EVMByID(id string) (evmChain, bool) {
	for _, c := range EVMChains {
		if c.ID == id {
			return c, true
		}
	}
	if basics.IsUSD(id) {
		return USDChain(id), true
	}
	if id == basics.SolID {
		return SolChain(), true
	}
	return evmChain{}, false
}

// IsEVM reports whether a coin is on one of the EVM chains (dollars too).
func IsEVM(id string) bool { _, ok := EVMByID(id); return ok }

// EVMConfig is the engine config for an EVM chain. rpcURL, when set, is an
// already-running node; otherwise Anvil (if installed) or Hardhat (from
// hardhatDir) is started on a free port with the chain's test chain ID.
func EVMConfig(c evmChain, anvilPath, hardhatDir, rpcURL string) EthConfig {
	t := c.Ticker
	model := "CastleVault smart contract: both sides sign every state, during an exit only a newer state can replace an older one, and the exchange can lock " + t + " so you can buy from it."
	if c.ID != "eth" {
		model = "The same CastleVault contract as on Ethereum, on a local " + c.Name + " test chain (chain ID " + fmt.Sprint(c.ChainID) + ", as on its public test network)."
	}
	if c.ID == basics.SolID {
		model = "The CastleVault program, with the same rules as the contract on Ethereum: both sides sign every state, and during an exit only a newer state can replace an older one. " +
			"This local chain is a small stand-in for Solana with the program's rules written out in Go (Solana's own test chain can't skip time)."
	}
	return EthConfig{
		Info: talk.ChainInfo{ID: c.ID, Name: c.Name, Ticker: t, ClockUnit: "seconds", BlockMinutes: c.BlockSecs / 60,
			MineButtons: []talk.MineButton{{Label: "Mine 1 block", N: 1}, {Label: "Skip 1 hour", Secs: 3600},
				{Label: "Skip 1 day", Secs: 86400, Title: "Moves the chain's clock forward 24 hours"}},
			ClaimLabel: "Pay out after the window", DefaultLock: "1", DefaultOrder: "0.6",
			Model: model, DualFund: true, TestCash: true, EVM: true, Color: c.Color, Badge: c.Badge},
		AnvilPath: anvilPath, HardhatDir: hardhatDir, RPCURL: rpcURL, ChainID: c.ChainID,
		InstallHint: "Install Anvil (part of Foundry), or Hardhat in " + DefaultHardhatDir() + " (npm.cmd install hardhat), or start with -eth-rpc. See the README.",
		ExitDelay:   86400, DefaultPrice: basics.Dollars(c.Price),
	}
}

// DefaultHardhatDir is where the README has Hardhat installed.
func DefaultHardhatDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "castlekeep-eth")
}

func HardhatInstalled(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "node_modules", "hardhat", "internal", "cli", "bootstrap.js"))
	return err == nil
}

// StartHardhat starts "hardhat node" from dir on port with chainID. The config
// file is written to a temporary folder, so dir is never changed.
func StartHardhat(dir string, chainID int64, port int) (*exec.Cmd, error) {
	return startHardhatAt(dir, chainID, port, 0)
}

// startHardhatAt is StartHardhat with the first block at genesis (unix
// seconds; 0: now), so a kept chain can be replayed with the same hashes.
func startHardhatAt(dir string, chainID int64, port int, genesis int64) (*exec.Cmd, error) {
	if !HardhatInstalled(dir) {
		return nil, fmt.Errorf("Hardhat isn't installed in %s", dir)
	}
	cfgDir := filepath.Join(os.TempDir(), "castlekeep-hardhat", fmt.Sprint(port))
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		return nil, err
	}
	cfg := filepath.Join(cfgDir, "hardhat.config.js")
	body := "module.exports = { networks: { hardhat: { allowBlocksWithSameTimestamp: true,"
	if chainID != 0 {
		body += fmt.Sprintf(" chainId: %d,", chainID)
	}
	if genesis != 0 {
		body += fmt.Sprintf(" initialDate: %q,", time.Unix(genesis, 0).UTC().Format(time.RFC3339))
	}
	body += " } } };\n"
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		return nil, err
	}
	node, err := exec.LookPath(basics.Exe("node"))
	if err != nil {
		return nil, fmt.Errorf("Node.js isn't installed (needed for Hardhat)")
	}
	cmd := exec.Command(node, filepath.Join(dir, "node_modules", "hardhat", "internal", "cli", "bootstrap.js"),
		"node", "--port", fmt.Sprint(port), "--config", cfg)
	cmd.Dir = cfgDir
	cmd.Env = append(os.Environ(), "NODE_PATH="+filepath.Join(dir, "node_modules"), "HARDHAT_DISABLE_TELEMETRY_PROMPT=true")
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("couldn't start Hardhat: %v", err)
	}
	return cmd, nil
}

func EVMName(id string) string  { c, _ := EVMByID(id); return c.Name }
func EVMColor(id string) string { c, _ := EVMByID(id); return c.Color }
func EVMBadge(id string) string { c, _ := EVMByID(id); return c.Badge }

// ChainOrder puts chains in the order the pages show them: Bitcoin,
// Litecoin, then the EVM chains as listed in EVMChains.
func ChainOrder(id string) int {
	switch id {
	case "btc":
		return 0
	case "ltc":
		return 1
	}
	for i, c := range EVMChains {
		if c.ID == id {
			return 2 + i
		}
	}
	if id == basics.SolID {
		return 2 + len(EVMChains)
	}
	for i, n := range basics.USDNets {
		if n.ID == id {
			return 3 + len(EVMChains) + i // dollars come last
		}
	}
	return 100
}

func SortChains(ids []string) {
	sort.Slice(ids, func(i, j int) bool { return ChainOrder(ids[i]) < ChainOrder(ids[j]) })
}

// NetName is the chain and its public test network in a few words, e.g.
// "Ethereum Sepolia", "Base Sepolia" or "BNB Chain testnet".
func (c evmChain) NetName() string {
	if basics.IsUSD(c.ID) {
		return c.Name
	}
	if strings.HasPrefix(c.Network, c.Name) || strings.HasPrefix(c.Network, strings.Fields(c.Name)[0]) {
		return c.Network
	}
	return c.Name + " " + c.Network
}

const RuleSig = `ecrecover(state, userSig)     == user      // else "missing a valid user signature"
ecrecover(state, exchangeSig) == exchange  // else "missing a valid exchange signature"`

// EVMID is the chain a message is for. Empty means Ethereum, as before
// there were other EVM chains.
func EVMID(chain string) string {
	if chain == "" {
		return "eth"
	}
	return chain
}

// VaultNumber reads a vault's number on a contract, as both programs write it:
// plain digits, and no more than the contract can have (on Solana: an address
// and a slot, nodes/sol_engine.go).
func VaultNumber(chain, s string) (id *big.Int, ok bool) {
	bits := 256
	if IsSol(chain) {
		bits = 320
	}
	if len(s) > 97 {
		return nil, false
	}
	id, ok = new(big.Int).SetString(s, 10)
	if !ok || id.Sign() < 0 || id.BitLen() > bits || id.String() != s {
		return nil, false
	}
	return id, true
}
