package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"castlekeep-console/nodes"
	"castlekeep-console/store"
)

// The exchange, wallets and watchtower keep their files for the public test
// networks (chains run with -network signet or testnets) in a folder of their
// own, so switching between those and the private test chains doesn't mix
// them up. The chains program has its own folders already (chains, chains-signet).
const publicFolder = "testnets"

// onPublic says whether the chains program runs the public test networks.
func onPublic(cfgs map[string]nodes.UTXOConfig, eps map[string]*nodes.EthEndpoint) bool {
	for _, c := range cfgs {
		if c.Network == "signet" {
			return true
		}
	}
	for _, ep := range eps {
		if ep != nil && ep.Public {
			return true
		}
	}
	return false
}

// netFile is where a program keeps its file: in data for the private test
// chains, in data\testnets for the public test networks. A file made on the
// public test networks before they had their own folder is still in data
// itself: it is moved to data\testnets first (moved, never deleted), unless
// there is a file there already.
func netFile(data, name string, public bool) string {
	old, to := filepath.Join(data, name), filepath.Join(data, publicFolder, name)
	if madeOnPublic(old) {
		if _, err := os.Stat(to); err != nil {
			if err := os.MkdirAll(filepath.Dir(to), 0o700); err == nil && os.Rename(old, to) == nil {
				if _, err := os.Stat(store.ChangesFile(old)); err == nil {
					if err := os.Rename(store.ChangesFile(old), store.ChangesFile(to)); err != nil {
						fmt.Println("Couldn't move", store.ChangesFile(old), "with it:", err)
					}
				}
				if public {
					fmt.Println("Moved", old, "to", to, "(files for the public test networks now have a folder of their own).")
				} else {
					fmt.Println(old, "was made on the public test networks, so it was moved to", to,
						"(it's used again when the chains run with -network testnets). A new one starts for the private test chains.")
				}
			}
		}
	}
	if public {
		return to
	}
	return old
}

// madeOnPublic: was the file at path made on Bitcoin's signet? (A file with
// a password can't be read here: it stays where it is.)
func madeOnPublic(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var f struct {
		Chains map[string]struct{ Tag string }
	}
	return json.Unmarshal(data, &f) == nil && f.Chains["btc"].Tag == nodes.SignetBlock1
}

func walletFile(name string) string {
	if name == "" {
		return "wallet.json"
	}
	return "wallet-" + strings.ToLower(name) + ".json"
}

// keepChain makes a test chain last between runs: it lives in dir, on a fixed
// RPC port. (btcd and ltcd wipe a regtest chain every time they start, so
// the engine saves each block it mines and feeds them back in on the next
// start; see replayBlocks.)
func keepChain(cfg *nodes.UTXOConfig, dir string, port int) {
	cfg.DataDir, cfg.RPCPort = dir, port
}
