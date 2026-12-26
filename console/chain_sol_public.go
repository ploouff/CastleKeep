package main

// Solana's public TEST network (devnet) for the separate programs:
//
//	go run . chains -network testnets -coins sol
//
// It works like the public EVM networks (chain_evm_public.go): the exchange
// puts the vault program there itself once its address has test coins, tells
// the chains program where it is, and a wallet only uses a program whose code
// is exactly the one built into this version, and that nobody can change any
// more.
//
// A program is too big for one transaction. The exchange writes it into a
// buffer account piece by piece, then one last transaction turns that into the
// program and gives up the right to change it. Its addresses follow from the
// exchange's key and the code, so an exchange that stopped half way goes on
// where it was.
//
// Every program asks its node which network it's on before it asks or sends it
// anything else (solNet): a signature on Solana doesn't say which network it's
// for, as one on Ethereum does.
//
// Test networks only. Not audited.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
)

// solGenesis is the first block of each of Solana's networks: it says which
// one a node is on.
var solGenesis = map[string]string{
	"5eykt4UsFv8P8NJdTREpY1vzqKqZKvdpKuc147dw2N9d": "mainnet",
	"4uhcVJyU9pJkvQyS88uRDiswHXSCkY3zQawwpjk2NsNY": "testnet",
	"EtWTRABZaYq6iMfeYKouRu166VU2xqa1wcaWoxPkrZBG": "devnet",
}

// checkSolana refuses anything but Solana's devnet.
func checkSolana(url string, c evmChain) error {
	var first string
	if err := newSolNode(url).ask("getGenesisHash", &first); err != nil {
		return fmt.Errorf("no answer from %s: %v", url, err)
	}
	return solNetIs(first, url, c)
}

func solNetIs(first, url string, c evmChain) error {
	switch net := solGenesis[first]; {
	case net == "mainnet":
		return fmt.Errorf("%w: the node at %s is on Solana's MAIN network, where coins are real. Castlekeep only runs on test networks", errMainnet, url)
	case net == "":
		return fmt.Errorf("the node at %s is on a network Castlekeep doesn't know (first block %s), not %s", url, first, c.netName())
	case net != c.Network:
		return fmt.Errorf("the node at %s is on Solana's %s, not %s", url, net, c.netName())
	}
	return nil
}

// solNet is an error unless a public node is on devnet. A yes is kept, and so
// is a no for a minute; without an answer it asks again next time.
func (e *EthEngine) solNet() error {
	if !e.public {
		return nil
	}
	b := e.sol
	b.netMu.Lock()
	defer b.netMu.Unlock()
	if b.netOK || b.netBad != nil && time.Since(b.netAt) < time.Minute {
		return b.netBad
	}
	raw, err := e.call("getGenesisHash")
	if err != nil {
		return err
	}
	var first string
	if err := json.Unmarshal(raw, &first); err != nil {
		return err
	}
	b.netBad, b.netAt = solNetIs(first, e.url, solChain()), time.Now()
	b.netOK = b.netBad == nil
	return b.netBad
}

const (
	solBufferHead  = 37 // what the loader writes before a buffer's bytes
	solProgramHead = 45 // and before a program's code
	solPiece       = 900
	solPieces      = 10 // sent at once: public nodes only take so many
)

func solRentOf(size int) uint64 { return uint64(128+size) * 6960 }

func solCreate(from, at solAddr, size int, owner solAddr) solStep {
	d := binary.LittleEndian.AppendUint32(nil, 0)
	d = append(append(d, le64(solRentOf(size), uint64(size))...), owner[:]...)
	return solStep{solSystem, []solAcct{{from, true, true}, {at, true, true}}, d}
}

func solLoad(kind uint32, data []byte, accts ...solAcct) solStep {
	return solStep{solLoader, accts, append(binary.LittleEndian.AppendUint32(nil, kind), data...)}
}

// solDeploy does the next thing for putting the vault program on the network.
// It gives the program's address once it's there for good, else a note.
func (e *EthEngine) solDeploy(key *btcec.PrivateKey) (addr, note string, err error) {
	n, code := e.sol.node, e.solBin()
	for id, at := range e.sol.sent {
		done, err := n.done(id)
		if nodeQuiet(err) {
			return "", "", err
		}
		if done || err != nil || time.Since(at) > 90*time.Second {
			delete(e.sol.sent, id) // (what it was for is looked at below, and sent again if it didn't happen)
		}
	}
	if len(e.sol.sent) > 0 {
		return "", e.sol.note, nil
	}
	e.reads().forget()
	me := solKeyOf(key)
	from := solAddrOf(me)
	made := func(what string) (ed25519.PrivateKey, solAddr) {
		h, c := sha256.New(), sha256.Sum256(code)
		h.Write([]byte("castlekeep-solana-" + what))
		h.Write(key.Serialize())
		h.Write(c[:])
		k := ed25519.NewKeyFromSeed(h.Sum(nil))
		return k, solAddrOf(k)
	}
	programKey, program := made("program")
	bufferKey, buffer := made("buffer")
	if ok, err := e.solCode(program.String()); ok || err != nil {
		return program.String(), "", err
	}
	send := func(what string, steps []solStep, keys ...ed25519.PrivateKey) error {
		id, err := n.send(steps, append([]ed25519.PrivateKey{me}, keys...)...)
		if err != nil {
			return err
		}
		if e.sol.sent == nil {
			e.sol.sent = map[string]time.Time{}
		}
		e.sol.sent[id], e.sol.note = time.Now(), what
		return nil
	}
	codeAt, _ := solProgramAddress(solLoader, program[:])
	fix := solLoad(4, nil, solAcct{codeAt, false, true}, solAcct{from, true, false})
	there, _, err := n.data(solLoader, program)
	if err != nil {
		return "", "", err
	}
	if there != nil {
		note = "The program is on the network. Making sure nobody can change it any more."
		return "", note, send(note, []solStep{fix})
	}
	has, _, err := n.data(solLoader, buffer)
	if err != nil {
		return "", "", err
	}
	if has == nil {
		bal, err := n.balance(from)
		if err != nil {
			return "", "", err
		}
		pieces := (len(code) + solPiece - 1) / solPiece
		need := solRentOf(solProgramHead+len(code)) + solRentOf(36) + solEmptyRent + uint64(pieces+10)*2*solSignFee
		if bal < need {
			return "", fmt.Sprintf("Waiting for test coins at the address above: putting the program on this network takes %s.", fmtCoin(solUnits(need)+1, "SOL")), nil
		}
		note = "Putting the program on the network: making room for it."
		return "", note, send(note, []solStep{
			solCreate(from, buffer, solBufferHead+len(code), solLoader),
			solLoad(0, nil, solAcct{buffer, false, true}, solAcct{from, false, false}),
		}, bufferKey)
	}
	if len(has) != solBufferHead+len(code) {
		return "", "", fmt.Errorf("the buffer at %s has the wrong size", buffer)
	}
	left := 0
	for at := 0; at < len(code); at += solPiece {
		piece := code[at:min(at+solPiece, len(code))]
		if bytes.Equal(has[solBufferHead+at:][:len(piece)], piece) {
			continue
		}
		if left++; left > solPieces {
			continue
		}
		d := binary.LittleEndian.AppendUint32(nil, uint32(at))
		d = append(append(d, le64(uint64(len(piece)))...), piece...)
		note = fmt.Sprintf("Putting the program on the network: %d of %d parts written.", at/solPiece, (len(code)+solPiece-1)/solPiece)
		if err := send(note, []solStep{solLoad(1, d, solAcct{buffer, false, true}, solAcct{from, true, false})}); err != nil {
			return "", note, err
		}
	}
	if left > 0 {
		return "", note, nil
	}
	note = "Putting the program on the network: the last step."
	return "", note, send(note, []solStep{
		solCreate(from, program, 36, solLoader),
		solLoad(2, le64(uint64(len(code))), solAcct{from, true, true}, solAcct{codeAt, false, true}, solAcct{program, false, true}, solAcct{buffer, false, true},
			solAcct{solRentAt, false, false}, solAcct{solClockAt, false, false}, solAcct{solSystem, false, false}, solAcct{from, true, false}),
		fix,
	}, programKey)
}

var solRentAt = mustSolAddr("SysvarRent111111111111111111111111111111111")

// solSetup is evmSetup for Solana (x.mu held): the vault program first, then
// the one for dollars.
func (x *Exchange) solSetup(xe *xEth) {
	c := xe.c
	have := evmContracts{Main: c.contract}
	usd := x.evm[usdOn(xe.id)]
	if usd != nil {
		have.USD = usd.c.contract
	}
	if have.Main != "" {
		if usd != nil && have.USD == "" && x.solSetupUSD(xe, usd) {
			have.USD = usd.c.contract
		}
		if xe.announced != have && xe.announce != nil && time.Since(xe.lastTry) >= 2*setupEvery {
			xe.lastTry = time.Now()
			if xe.announce(have) == nil {
				xe.announced = have
			}
		}
		return
	}
	if time.Since(xe.lastTry) < setupEvery {
		return
	}
	xe.lastTry = time.Now()
	if xe.lookup != nil && len(c.sol.sent) == 0 {
		// One program for all the exchanges: use the one another exchange put there.
		if at := xe.lookup().Main; at != "" && c.codeOK(at) {
			c.contract, xe.setupNote, xe.lastTry = at, "", time.Time{}
			fmt.Printf("%s: using the CastleVault program at %s\n", evmName(xe.id), at)
			return
		}
	}
	addr, note, err := c.solDeploy(xe.key)
	if err != nil {
		note = "Couldn't put the program on the network yet: " + err.Error()
		xe.lastTry = time.Now().Add(5 * setupEvery) // try again in about 30 s
	}
	if note != "" && note != xe.setupNote {
		fmt.Printf("%s: %s\n", evmName(xe.id), note)
	}
	xe.setupNote = note
	if err == nil && addr != "" {
		c.contract, xe.setupNote, xe.lastTry = addr, "", time.Time{}
		fmt.Printf("%s: the exchange put the CastleVault program at %s\n", evmName(xe.id), addr)
	}
}
