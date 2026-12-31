package demo

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/rules"
	"castlekeep-console/store"
)

// minerRec is what a kept test chain needs besides the node's own data: the
// key its blocks are mined to, and the next coinbase the faucet may spend.
type minerRec struct {
	Key    basics.KeyHex
	NextCB int64
}

// loadMiner reads the kept chain's mining key, or saves a new one (e.dir set).
func (e *UTXOEngine) loadMiner() error {
	path := filepath.Join(e.dir, "miner.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return store.WriteFile(path, e.minerJSON())
	}
	if err != nil {
		return err
	}
	var r minerRec
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("%s is damaged: %v", path, err)
	}
	k, err := r.Key.Key()
	if err != nil {
		return err
	}
	e.Miner, e.minerPk, e.nextCB = k, rules.WalletScript(k), r.NextCB
	return nil
}

func (e *UTXOEngine) minerJSON() []byte {
	b, _ := json.MarshalIndent(minerRec{basics.KeyRec(e.Miner), e.nextCB}, "", " ")
	return b
}

// saveMiner records which coinbase the faucet spends next (kept chains only).
func (e *UTXOEngine) saveMiner() {
	if e.Cfg.DataDir != "" {
		if err := store.WriteFile(filepath.Join(e.dir, "miner.json"), e.minerJSON()); err != nil {
			fmt.Println("Couldn't save the test chain's faucet position:", err)
		}
	}
}

// keepBlocks appends every block mined since the last call to blocks.txt
// (kept chains only), one block per line as hex.
func (e *UTXOEngine) keepBlocks() error {
	if e.Cfg.DataDir == "" || e.signet() {
		return nil
	}
	tip, err := e.RPC.GetBlockCount()
	if err != nil || tip <= e.kept {
		return err
	}
	f, err := os.OpenFile(filepath.Join(e.dir, "blocks.txt"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	for h := e.kept + 1; h <= tip; h++ {
		hash, err := e.RPC.GetBlockHash(h)
		if err != nil {
			return err
		}
		// Raw block as hex: btcd wants verbosity 0, older nodes the word false.
		raw, err := e.RPC.RawRequest("getblock", []json.RawMessage{basics.JSONStr(hash.String()), json.RawMessage("0")})
		if err != nil {
			raw, err = e.RPC.RawRequest("getblock", []json.RawMessage{basics.JSONStr(hash.String()), json.RawMessage("false")})
		}
		if err != nil {
			return err
		}
		var hexBlock string
		if err := json.Unmarshal(raw, &hexBlock); err != nil {
			return err
		}
		if _, err := f.WriteString(hexBlock + "\n"); err != nil {
			return err
		}
		e.kept = h
	}
	return nil
}

// replayBlocks feeds the kept blocks back into the node, which starts every
// run with an empty regtest chain. The node checks each block again.
func (e *UTXOEngine) replayBlocks() error {
	data, err := os.ReadFile(filepath.Join(e.dir, "blocks.txt"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	lines := strings.Fields(string(data))
	for i, b := range lines {
		if i%50 == 0 {
			e.Mu.Lock()
			e.progress = fmt.Sprintf("Loading the kept test chain… block %d of %d", i, len(lines))
			e.Mu.Unlock()
		}
		raw, err := e.RPC.RawRequest("submitblock", []json.RawMessage{basics.JSONStr(b)})
		if err != nil {
			return fmt.Errorf("the kept %s chain didn't load at block %d: %v", e.Cfg.Info.Name, i+1, err)
		}
		if s := strings.Trim(string(raw), `"`); s != "null" && s != "" {
			return fmt.Errorf("the kept %s chain didn't load at block %d: %s", e.Cfg.Info.Name, i+1, s)
		}
	}
	e.kept = int64(len(lines))
	return nil
}
