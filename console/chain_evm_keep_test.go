//go:build !js

package main

// The kept EVM chain: trade through the recorder, stop the Hardhat node,
// start a new one from the saved file, and check that the chain came back
// exactly (same blocks, same contract, same vault, same transaction hashes).

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
)

func TestKeptEVMChainRestarts(t *testing.T) {
	if !nodes.HardhatInstalled(nodes.DefaultHardhatDir()) {
		t.Skipf("Hardhat isn't installed in %s", nodes.DefaultHardhatDir())
	}
	c, _ := nodes.EVMByID("pol")
	file := filepath.Join(t.TempDir(), "evm-pol.jsonl")
	port := basics.FreePort()
	k, err := nodes.StartKeptEVM(c, nodes.DefaultHardhatDir(), file, port)
	if err != nil {
		t.Fatal(err)
	}
	e := demo.NewEthDemo(nodes.EVMConfig(c, "", "", k.URL))
	e.UseAccount(talk.NewAccount())
	e.Start()
	for !e.Snapshot().Ready {
		if s := e.Snapshot(); s.InitErr != "" {
			k.Stop()
			t.Fatal(s.InitErr)
		}
		time.Sleep(200 * time.Millisecond)
	}
	do := func(r talk.ActionReq) {
		t.Helper()
		if err := e.Do(r); err != nil {
			k.Stop()
			t.Fatalf("%s: %v", r.Action, err)
		}
	}
	do(talk.ActionReq{Action: "lock", Sats: oneCoin})
	do(talk.ActionReq{Action: "mine", N: 1})
	do(talk.ActionReq{Action: "order", Side: "sell", Sats: 30_000_000})
	do(talk.ActionReq{Action: "exit"})
	do(talk.ActionReq{Action: "mine", Secs: 3600})

	type look struct {
		Height   int64
		Hash     string
		Contract string
		Vault    nodes.EthChainVault
		Amount   int64
		Receipt  int
		Time     int64
	}
	lookAt := func(ec *nodes.EthEngine, id string, openTx string) look {
		var l look
		l.Height, l.Contract, l.Time = ec.Height(), ec.Contract, ec.ChainTime()
		raw, _ := ec.Call("eth_getBlockByNumber", "latest", false)
		var b struct{ Hash string }
		json.Unmarshal(raw, &b)
		l.Hash = b.Hash
		e.Mu.Lock()
		vid := e.Vault.ID
		e.Mu.Unlock()
		cv, err := ec.ReadVaultID(vid)
		if err != nil {
			t.Fatal(err)
		}
		l.Vault = cv
		l.Amount = cv.Amount
		l.Receipt = ec.Receipt(openTx)
		return l
	}
	e.Mu.Lock()
	openTx := e.Vault.OpenTx
	e.Mu.Unlock()
	before := lookAt(e.EthEngine, "", openTx)
	ep := e.Endpoint()
	e.Stop()
	k.Stop()

	k2, err := nodes.StartKeptEVM(c, nodes.DefaultHardhatDir(), file, port)
	if err != nil {
		t.Fatal(err)
	}
	defer k2.Stop()
	t.Log("on restart:", k2.Note)
	after := lookAt(nodes.NewEthLight(ep), "", openTx)
	if before.Height != after.Height || before.Hash != after.Hash || before.Contract != after.Contract ||
		before.Vault != after.Vault || before.Amount != after.Amount || after.Receipt != 1 {
		t.Fatalf("the chain didn't come back the same:\nbefore %+v\nafter  %+v", before, after)
	}
	if after.Time < before.Time {
		t.Fatalf("the clock went back: %d before, %d after", before.Time, after.Time)
	}
	t.Logf("same block #%d (%s), same vault (exit started at %d), contract %s", after.Height, after.Hash[:10], after.Vault.ExitStart, after.Contract)
}
